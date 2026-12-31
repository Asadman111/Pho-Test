package imgmanager

import (
	"crypto/sha1"
	"encoding/binary"
	"encoding/hex"
	"fmt"
	"io"
	"io/fs"
	"log"
	"mime"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	pb "github.com/fregie/img_syncer/proto"
	"github.com/fregie/img_syncer/server/catalog"
	"github.com/fregie/img_syncer/server/util"
)

const (
	defaultWorkerNum          = 2
	defaultThumbnailMaxWidth  = 500
	defaultThumbnailMaxHeight = 500
	defaultThumbnailDir       = ".thumbnail"
)

type ImgManager struct {
	dri       StorageDrive
	driveMu   sync.RWMutex
	dirType   pb.DirectoryType
	dirTypeMu sync.RWMutex
	actCh     chan action
	stopCh    chan struct{}
	wg        sync.WaitGroup
	logger    *log.Logger
	opt       Option

	cat    *catalog.Catalog // 懒初始化，见 ensureCatalog
	catMu  sync.Mutex
	catDir string // 本地缓存目录，EnableCatalog 设置

	importMu sync.Mutex
	importer *catalog.Importer // 首次 StartImport 时创建

	// localThumbDir 导入缩略图缓存目录（catDir/thumbs/<指纹16位>/），
	// SetDriveID 时计算。atomic.Pointer：配置路径写、GetThumbnail 高频读。
	localThumbDir atomic.Pointer[string]
}

// StartImport 启动目录库导入扫描（异步，扫描远端整棵目录树）。
// 已有扫描在跑时返回 already=true。重复运行安全：按 path 主键覆盖，
// 可当对账用（NAS 上新增的文件重新导入即可入库）。
func (im *ImgManager) StartImport() (already bool, err error) {
	c := im.ensureCatalog()
	if c == nil {
		return false, fmt.Errorf("catalog not available (drive not set?)")
	}
	im.importMu.Lock()
	if im.importer == nil {
		im.importer = &catalog.Importer{}
	}
	imp := im.importer
	im.importMu.Unlock()
	var thumbDir string
	if p := im.localThumbDir.Load(); p != nil {
		thumbDir = *p
	}
	return imp.Start(im.Drive(), c, thumbDir), nil
}

// ImportStatus 返回导入进度快照（HTTP 状态接口轮询用）。
func (im *ImgManager) ImportStatus() catalog.ImportStatus {
	im.importMu.Lock()
	imp := im.importer
	im.importMu.Unlock()
	if imp == nil {
		return catalog.ImportStatus{}
	}
	return imp.Status()
}

// CatalogStatus 返回目录库概况（条目数 / 是否待推送 / 是否已导入）。
func (im *ImgManager) CatalogStatus() (count int, dirty, imported bool, err error) {
	c := im.ensureCatalog()
	if c == nil {
		return 0, false, false, fmt.Errorf("catalog not available")
	}
	count, err = c.Count()
	if err != nil {
		return
	}
	imported, _ = c.Imported()
	dirty = c.Dirty()
	return
}

// EnableCatalog 设置目录库本地缓存目录并启动周期推送。
// 由服务器启动时调用一次（run.go）；dir 为空则不启用目录库。
func (im *ImgManager) EnableCatalog(dir string) {
	if dir == "" {
		return
	}
	im.catMu.Lock()
	im.catDir = dir
	im.catMu.Unlock()
	go im.pushLoop()
}

// pushLoop 周期性把 dirty 的目录库推上云端。
// ponytail: 固定 5 分钟间隔；若对实时性有要求，升级路径是每批
// 同步完成后由 Dart 侧显式触发一次 Push（配合应用退后台钩子）。
func (im *ImgManager) pushLoop() {
	t := time.NewTicker(5 * time.Minute)
	defer t.Stop()
	for {
		select {
		case <-im.stopCh:
			return
		case <-t.C:
			c := im.ensureCatalog()
			if c == nil {
				continue
			}
			d, unlock := im.drive()
			if err := c.Push(d); err != nil {
				im.logger.Println("Error pushing catalog:", err)
			}
			unlock()
		}
	}
}

// ensureCatalog 懒初始化并返回目录库；不可用时返回 nil（未设目录 /
// drive 未就绪 / 网络错误），调用方回退原有路径，下次调用再重试。
// 注意：不得在持有 drive 读锁时调用——内部再取 drive() 会与
// SetDrive 的写锁互等造成死锁。
func (im *ImgManager) ensureCatalog() *catalog.Catalog {
	im.catMu.Lock()
	defer im.catMu.Unlock()
	if im.cat != nil {
		return im.cat
	}
	if im.catDir == "" {
		return nil
	}
	// Close 之后禁止 pushLoop 再把句柄开回来（否则关闭后文件仍被占用）
	select {
	case <-im.stopCh:
		return nil
	default:
	}
	d, unlock := im.drive()
	defer unlock()
	local := filepath.Join(im.catDir, "catalog.db")
	if err := catalog.Pull(d, local); err != nil {
		return nil
	}
	c, err := catalog.Open(local)
	if err != nil {
		im.logger.Println("Error opening catalog:", err)
		return nil
	}
	im.cat = c
	return c
}

// noteUploaded 上传成功后在目录库记一行。best-effort：
// 索引失败只记日志，不影响上传结果（索引可由扫描重建）。
func (im *ImgManager) noteUploaded(path, name string, date time.Time, size int64, isLive bool) {
	c := im.ensureCatalog()
	if c == nil {
		return
	}
	f := catalog.File{
		Path:        path,
		Name:        name,
		Date:        date,
		Size:        size,
		ContentType: mime.TypeByExtension(strings.TrimSuffix(filepath.Ext(path), ".aes")),
		IsLivePhoto: isLive,
	}
	if err := c.Upsert(f); err != nil {
		im.logger.Println("Error upserting catalog:", err)
	}
}

// readLocalThumb 从本地缓存目录读取导入生成的缩略图。
// 路径视为不可信输入：拒绝绝对路径与前导分隔符、.. 穿越。
func (im *ImgManager) readLocalThumb(path string) (*Image, bool) {
	dirP := im.localThumbDir.Load()
	if dirP == nil {
		return nil, false
	}
	cleaned := filepath.Clean(filepath.FromSlash(strings.TrimPrefix(path, "/")))
	sep := string(filepath.Separator)
	if filepath.IsAbs(cleaned) || strings.HasPrefix(cleaned, sep) ||
		cleaned == ".." || strings.HasPrefix(cleaned, ".."+sep) {
		return nil, false
	}
	full := filepath.Join(*dirP, cleaned)
	if !strings.HasPrefix(full, *dirP+sep) {
		return nil, false
	}
	f, err := os.Open(full)
	if err != nil {
		return nil, false
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, false
	}
	return &Image{
		Content:     f,
		Path:        path,
		Size:        fi.Size(),
		ContentType: mime.TypeByExtension(strings.TrimSuffix(filepath.Ext(path), ".aes")),
	}, true
}

// noteDeleted 删除成功后同步移除目录行。
func (im *ImgManager) noteDeleted(path string) {
	c := im.ensureCatalog()
	if c == nil {
		return
	}
	if err := c.Delete(path); err != nil {
		im.logger.Println("Error deleting catalog row:", err)
	}
}

type Option struct {
	WorkerNum          int
	ThumbnailMaxWidth  int
	ThumbnailMaxHeight int
	ThumbbailQuality   int
}

func NewImgManager(opt Option) *ImgManager {
	if opt.WorkerNum <= 0 {
		opt.WorkerNum = defaultWorkerNum
	}
	if opt.ThumbnailMaxWidth <= 0 {
		opt.ThumbnailMaxWidth = defaultThumbnailMaxWidth
	}
	if opt.ThumbnailMaxHeight <= 0 {
		opt.ThumbnailMaxHeight = defaultThumbnailMaxHeight
	}
	im := &ImgManager{
		actCh:  make(chan action, 10),
		stopCh: make(chan struct{}),
		logger: log.New(os.Stdout, "[ImgManager] ", log.LstdFlags),
		opt:    opt,
		dri:    &UnimplementedDrive{},
	}
	im.wg.Add(im.opt.WorkerNum)
	for i := 0; i < im.opt.WorkerNum; i++ {
		go im.runWorker()
	}
	return im
}

func (im *ImgManager) SetDirectoryType(dirType pb.DirectoryType) {
	im.dirTypeMu.Lock()
	defer im.dirTypeMu.Unlock()
	im.dirType = dirType
}

func (im *ImgManager) SetDrive(dri StorageDrive) {
	im.driveMu.Lock()
	defer im.driveMu.Unlock()
	if im.dri != nil {
		im.dri.Close()
	}
	im.dri = dri
}

const driveIDFile = "drive.id"

// SetDriveID 记录 drive 指纹（如 "smb|addr|share|root"），由 api 层在
// drive 配置成功后调用。指纹变化 = 用户换了存储：旧目录库缓存作废
// （它索引的是上一个存储的文件），下次 ensureCatalog 从新 drive 重新
// Pull；指纹相同（如每次启动重连同一配置）则保留本地缓存与 sidecar，
// 避免每次启动重新下载整库，也不会误删尚未推送的增量行。
func (im *ImgManager) SetDriveID(id string) {
	if id == "" {
		return
	}
	im.catMu.Lock()
	defer im.catMu.Unlock()
	if im.catDir == "" {
		return
	}
	// 缩略图缓存目录：按 drive 指纹隔离子目录，避免不同根的相对路径
	// 相撞。在"同指纹早退"之前计算，保证每次启动（id 文件命中早退）
	// 后缩略图目录依然可用。
	sum := sha1.Sum([]byte(id))
	dir := filepath.Join(im.catDir, "thumbs", hex.EncodeToString(sum[:])[:16])
	im.localThumbDir.Store(&dir)
	idPath := filepath.Join(im.catDir, driveIDFile)
	if old, err := os.ReadFile(idPath); err == nil && string(old) == id {
		return
	}
	if im.cat != nil {
		im.cat.Close()
		im.cat = nil
	}
	catalog.RemoveLocal(filepath.Join(im.catDir, "catalog.db"))
	os.WriteFile(idPath, []byte(id), 0o600) //nolint:errcheck
}

func (im *ImgManager) Drive() StorageDrive {
	im.driveMu.RLock()
	defer im.driveMu.RUnlock()
	return im.dri
}

// Close 优雅关闭：关闭 stopCh 通知所有 worker 退出，等待 worker 完成后返回
func (im *ImgManager) Close() error {
	close(im.stopCh)
	im.wg.Wait()
	im.catMu.Lock()
	if im.cat != nil {
		im.cat.Close()
		im.cat = nil
	}
	im.catMu.Unlock()
	return nil
}

func (im *ImgManager) drive() (StorageDrive, func()) {
	im.driveMu.RLock()
	return im.dri, func() { im.driveMu.RUnlock() }
}

type actType int

const (
	actDelete actType = iota
)

type action struct {
	t    actType
	path string
}

func (im *ImgManager) runWorker() {
	for {
		select {
		case <-im.stopCh:
			im.wg.Done()
			return
		case act := <-im.actCh:
			switch act.t {
			case actDelete:
				func() {
					d, unlock := im.drive()
					defer unlock()
					err := d.Delete(act.path)
					if err != nil {
						im.logger.Println("Error deleting image:", err)
					}
				}()
			}
		}
	}
}

type Options struct {
	EncyptOption EncryptOption
	IsLivePhoto  bool
}

// EncryptType 和常量已迁移至 encrypt.go

type EncryptOption struct {
	Type     EncryptType
	Password string
}

type OptionFunc func(*Options)

func WithEncrypt(opt EncryptOption) OptionFunc {
	return func(o *Options) {
		o.EncyptOption = opt
	}
}

func IsLivePhoto(isLivePhoto bool) OptionFunc {
	return func(o *Options) {
		o.IsLivePhoto = isLivePhoto
	}
}

func (im *ImgManager) genPath(name string, date time.Time, options Options) string {
	if date.IsZero() {
		date = time.Now()
	}
	if date.Before(time.Date(1990, 1, 1, 0, 0, 0, 0, time.UTC)) {
		date = time.Now()
	}
	im.dirTypeMu.RLock()
	dirType := im.dirType
	im.dirTypeMu.RUnlock()
	elems := []string{}
	switch dirType {
	case pb.DirectoryType_DIRECTORY_TYPE_01:
		elems = append(elems, date.Format("2006/01/02"))
	case pb.DirectoryType_DIRECTORY_TYPE_02:
		elems = append(elems, date.Format("20060102/"))
	default:
		elems = append(elems, date.Format("2006/01/02"))
	}
	if options.IsLivePhoto {
		elems = append(elems, fmt.Sprintf("live_%s", name[:len(name)-len(filepath.Ext(name))]))
	}
	elems = append(elems, name)
	path := filepath.Join(elems...)
	if options.EncyptOption.Password != "" {
		path = fixPath(path, options.EncyptOption.Type)
	}
	return path
}

// sizeCheckReader 校验 reader 实际产出的字节数与声明一致。
// 防止截断上传（reader 提前 EOF）被当作完整文件保存为损坏文件（issue #83/#82）。
// 实现 io.ReadCloser：Close 透传到底层 reader，保证 GCM 加密 pipe 能被正常关闭。
type sizeCheckReader struct {
	r    io.Reader
	n    int64
	want int64
}

func (s *sizeCheckReader) Read(p []byte) (int, error) {
	n, err := s.r.Read(p)
	s.n += int64(n)
	if err == io.EOF && s.n != s.want {
		return n, fmt.Errorf("upload size mismatch: got %d bytes, declared %d", s.n, s.want)
	}
	return n, err
}

func (s *sizeCheckReader) Close() error {
	if c, ok := s.r.(io.Closer); ok {
		return c.Close()
	}
	return nil
}

func (im *ImgManager) Upload(content io.Reader, contentSize int64, name string, date time.Time, opts ...OptionFunc) error {
	var options Options
	for _, opt := range opts {
		opt(&options)
	}
	plainSize := contentSize // 目录库记原始大小，非加密后大小
	path := im.genPath(name, date, options)
	if content == nil {
		return fmt.Errorf("content is nil")
	}
	reader, err := EncryptedReaderWraper(io.NopCloser(content), options.EncyptOption)
	if err != nil {
		im.logger.Println("Error encrypting:", err)
		return fmt.Errorf("error encrypting: %w", err)
	}
	if options.EncyptOption.Type != None && options.EncyptOption.Password != "" {
		contentSize = EncryptedContentSize(contentSize, options.EncyptOption.Type)
	}
	d, unlock := im.drive()
	e := d.Upload(path, &sizeCheckReader{r: reader, want: contentSize}, contentSize, date)
	unlock()
	if e != nil {
		im.logger.Println("Error uploading:", e)
		return fmt.Errorf("error uploading: %w", e)
	}
	// Live photo 的照片本体不进列表（RangeByDate 只列 live_ 目录里的视频），
	// 规范行由 UploadLiveVideo 写入，避免目录库出现幽灵条目。
	if !options.IsLivePhoto {
		im.noteUploaded(path, name, date, plainSize, false)
	}
	return nil
}

func (im *ImgManager) UploadThumbnail(thumbnailContent io.Reader, thumbnailSize int64, name string, date time.Time, opts ...OptionFunc) error {
	var options Options
	for _, opt := range opts {
		opt(&options)
	}
	if thumbnailContent == nil {
		return fmt.Errorf("thumbnail content is nil")
	}
	path := im.genPath(name, date, options)
	reader, err := EncryptedReaderWraper(io.NopCloser(thumbnailContent), options.EncyptOption)
	if err != nil {
		im.logger.Println("Error encrypting video:", err)
		return fmt.Errorf("error encrypting video: %w", err)
	}
	if options.EncyptOption.Type != None && options.EncyptOption.Password != "" {
		thumbnailSize = EncryptedContentSize(thumbnailSize, options.EncyptOption.Type)
	}
	d, unlock := im.drive()
	defer unlock()
	e := d.Upload(filepath.Join(defaultThumbnailDir, path),
		&sizeCheckReader{r: reader, want: thumbnailSize}, thumbnailSize, date)
	if e != nil {
		im.logger.Printf("Error uploading %s: %s", path, e)
		return fmt.Errorf("error uploading %s thumbnail: %w", path, e)
	}
	return nil
}

func (im *ImgManager) UploadLiveVideo(content io.Reader, size int64, name string, date time.Time, opts ...OptionFunc) error {
	var options Options
	for _, opt := range opts {
		opt(&options)
	}
	if content == nil {
		return fmt.Errorf("thumbnail content is nil")
	}
	plainSize := size
	path := im.genPath(name, date, options)
	reader, err := EncryptedReaderWraper(io.NopCloser(content), options.EncyptOption)
	if err != nil {
		im.logger.Println("Error encrypting video:", err)
		return fmt.Errorf("error encrypting video: %w", err)
	}
	if options.EncyptOption.Type != None && options.EncyptOption.Password != "" {
		size = EncryptedContentSize(size, options.EncyptOption.Type)
	}
	d, unlock := im.drive()
	e := d.Upload(path, &sizeCheckReader{r: reader, want: size}, size, date)
	unlock()
	if e != nil {
		im.logger.Printf("Error uploading %s: %s", path, e)
		return fmt.Errorf("error uploading %s thumbnail: %w", path, e)
	}
	// live_ 目录里的视频就是 RangeByDate 列出的规范行（IsLivePhoto=true）
	im.noteUploaded(path, name, date, plainSize, true)
	return nil
}

func (im *ImgManager) GetImg(path string, opts ...OptionFunc) (*Image, error) {
	var options Options
	for _, opt := range opts {
		opt(&options)
	}
	img := &Image{}
	var err error
	var rc io.ReadCloser
	d, unlock := im.drive()
	defer unlock()
	rc, img.Size, err = d.Download(path)
	if err != nil {
		return img, err
	}
	encType := getPathEncType(path)
	if encType != None {
		detectedType, restoredRc, err := DetectEncryptFormat(rc)
		if err != nil {
			return img, err
		}
		options.EncyptOption.Type = detectedType
		img.Content, err = DecryptedReaderWraper(restoredRc, options.EncyptOption)
		if err != nil {
			return img, err
		}
		img.Size = DecryptedContentSize(img.Size, detectedType)
	} else {
		img.Content = rc
	}
	img.Path = path
	if filepath.Ext(path) == ".aes" {
		img.ContentType = mime.TypeByExtension(filepath.Ext(strings.TrimSuffix(path, ".aes")))
	} else {
		img.ContentType = mime.TypeByExtension(filepath.Ext(path))
	}
	return img, nil
}

func (im *ImgManager) GetOffset(path string, offset int64, opts ...OptionFunc) (*Image, error) {
	var options Options
	for _, opt := range opts {
		opt(&options)
	}
	if getPathEncType(path) != None {
		// 加密文件：先读 header 判断 GCM/CFB
		d, unlock := im.drive()
		rc, storedSize, err := d.Download(path)
		if err != nil {
			unlock()
			return nil, err
		}
		magic := make([]byte, gcmMagicLen)
		if _, err := io.ReadFull(rc, magic); err != nil {
			rc.Close()
			unlock()
			return nil, fmt.Errorf("failed to read magic bytes: %w", err)
		}
		if string(magic) == gcmMagic {
			// GCM 路径 — 支持任意 offset
			// 继续读剩余 header: salt(16B) + chunkSize(4B)
			headerRemain := make([]byte, gcmSaltLen+4)
			if _, err := io.ReadFull(rc, headerRemain); err != nil {
				rc.Close()
				unlock()
				return nil, fmt.Errorf("failed to read GCM header: %w", err)
			}
			rc.Close() // 释放第一次 Download
			unlock()   // 释放 drive 锁

			salt := make([]byte, gcmSaltLen)
			copy(salt, headerRemain[:gcmSaltLen])
			chunkSize := binary.BigEndian.Uint32(headerRemain[gcmSaltLen:])

			chunkIndex := offset / int64(chunkSize)
			withinChunk := offset % int64(chunkSize)
			ciphertextStart := int64(gcmHeaderLen) + chunkIndex*(int64(chunkSize)+int64(gcmNonceSize)+int64(gcmTagSize))

			d2, unlock2 := im.drive()
			diskRc, diskSize, err := d2.DownloadWithOffset(path, ciphertextStart)
			if err != nil {
				unlock2()
				return nil, err
			}
			if diskSize != storedSize {
				diskRc.Close()
				unlock2()
				return nil, fmt.Errorf("stored size mismatch: first=%d second=%d", storedSize, diskSize)
			}

			seekRc, err := NewGcmSeekReader(diskRc, options.EncyptOption.Password, GcmSeekOpts{
				ChunkSize:         chunkSize,
				Salt:              salt,
				TotalStoredSize:   storedSize,
				StartChunkIndex:   chunkIndex,
				WithinChunkOffset: withinChunk,
			})
			if err != nil {
				unlock2()
				return nil, err
			}

			img := &Image{
				Content:     seekRc,
				Size:        DecryptedContentSize(storedSize, AES_256_GCM),
				Path:        path,
				ContentType: mime.TypeByExtension(strings.TrimSuffix(filepath.Ext(path), ".aes")),
			}
			// 注意：seekRc.Close() 负责关闭 diskRc，但 drive 锁需要在此释放
			unlock2()
			return img, nil
		}
		// CFB 旧路径：不支持 seek，仅 offset=0 走 GetImg 兜底
		rc.Close()
		unlock()
		if offset == 0 {
			return im.GetImg(path, opts...)
		}
		return nil, fmt.Errorf("encrypted file (CFB) not support get offset")
	}
	img := &Image{}
	var err error
	d, unlock := im.drive()
	defer unlock()
	img.Content, img.Size, err = d.DownloadWithOffset(path, offset)
	if err != nil {
		return img, err
	}
	img.Path = path
	if filepath.Ext(path) == ".aes" {
		img.ContentType = mime.TypeByExtension(filepath.Ext(strings.TrimSuffix(path, ".aes")))
	} else {
		img.ContentType = mime.TypeByExtension(filepath.Ext(path))
	}
	return img, nil
}

func (im *ImgManager) GetThumbnail(path string, opts ...OptionFunc) (*Image, error) {
	// 本地导入缩略图缓存优先（导入期生成，不经远端 .thumbnail）
	if img, ok := im.readLocalThumb(path); ok {
		return img, nil
	}
	var options Options
	for _, opt := range opts {
		opt(&options)
	}
	img := &Image{}
	var err error
	var rc io.ReadCloser
	thumbnailPath := filepath.Join(defaultThumbnailDir, path)
	d, unlock := im.drive()
	defer unlock()
	rc, img.Size, err = d.Download(thumbnailPath)
	if err != nil {
		return img, fmt.Errorf("error downloading thumbnail: %w", err)
	}
	encType := getPathEncType(path)
	if encType != None {
		detectedType, restoredRc, err := DetectEncryptFormat(rc)
		if err != nil {
			return img, fmt.Errorf("error detecting encrypt format: %w", err)
		}
		options.EncyptOption.Type = detectedType
		img.Content, err = DecryptedReaderWraper(restoredRc, options.EncyptOption)
		if err != nil {
			return img, fmt.Errorf("error decrypting thumbnail: %w", err)
		}
		img.Size = DecryptedContentSize(img.Size, detectedType)
	} else {
		img.Content = rc
	}
	img.Path = thumbnailPath
	if filepath.Ext(path) == ".aes" {
		img.ContentType = mime.TypeByExtension(filepath.Ext(strings.TrimSuffix(path, ".aes")))
	} else {
		img.ContentType = mime.TypeByExtension(filepath.Ext(thumbnailPath))
	}
	return img, nil
}

func (im *ImgManager) GetLiveVideoOffset(path string, offset int64, opts ...OptionFunc) (*Image, error) {
	var options Options
	for _, opt := range opts {
		opt(&options)
	}
	var videoPath string
	dir := filepath.Dir(path)
	func() {
		d, unlock := im.drive()
		defer unlock()
		d.Range(dir, func(info fs.FileInfo) bool {
			name := info.Name()
			nameWithoutExt := filepath.Base(name)[:len(filepath.Base(name))-len(filepath.Ext(name))]
			pathNameWithoutExt := filepath.Base(path)[:len(filepath.Base(path))-len(filepath.Ext(path))]
			if util.IsVideo(name) && nameWithoutExt == pathNameWithoutExt {
				videoPath = filepath.Join(dir, name)
				return false
			}
			return true
		})
	}()
	if videoPath == "" {
		return nil, fmt.Errorf("video not found")
	}
	if getPathEncType(videoPath) != None {
		// 加密视频：先读 header 判断 GCM/CFB
		d, unlock := im.drive()
		rc, storedSize, err := d.Download(videoPath)
		if err != nil {
			unlock()
			return nil, err
		}
		magic := make([]byte, gcmMagicLen)
		if _, err := io.ReadFull(rc, magic); err != nil {
			rc.Close()
			unlock()
			return nil, fmt.Errorf("failed to read magic bytes: %w", err)
		}
		if string(magic) == gcmMagic {
			// GCM 路径 — 支持任意 offset
			headerRemain := make([]byte, gcmSaltLen+4)
			if _, err := io.ReadFull(rc, headerRemain); err != nil {
				rc.Close()
				unlock()
				return nil, fmt.Errorf("failed to read GCM header: %w", err)
			}
			rc.Close()
			unlock()

			salt := make([]byte, gcmSaltLen)
			copy(salt, headerRemain[:gcmSaltLen])
			chunkSize := binary.BigEndian.Uint32(headerRemain[gcmSaltLen:])

			chunkIndex := offset / int64(chunkSize)
			withinChunk := offset % int64(chunkSize)
			ciphertextStart := int64(gcmHeaderLen) + chunkIndex*(int64(chunkSize)+int64(gcmNonceSize)+int64(gcmTagSize))

			d2, unlock2 := im.drive()
			diskRc, diskSize, err := d2.DownloadWithOffset(videoPath, ciphertextStart)
			if err != nil {
				unlock2()
				return nil, err
			}
			if diskSize != storedSize {
				diskRc.Close()
				unlock2()
				return nil, fmt.Errorf("stored size mismatch: first=%d second=%d", storedSize, diskSize)
			}

			seekRc, err := NewGcmSeekReader(diskRc, options.EncyptOption.Password, GcmSeekOpts{
				ChunkSize:         chunkSize,
				Salt:              salt,
				TotalStoredSize:   storedSize,
				StartChunkIndex:   chunkIndex,
				WithinChunkOffset: withinChunk,
			})
			if err != nil {
				unlock2()
				return nil, err
			}

			img := &Image{
				Content:     seekRc,
				Size:        DecryptedContentSize(storedSize, AES_256_GCM),
				Path:        videoPath,
				ContentType: util.ContentTypeByExtension(filepath.Ext(strings.TrimSuffix(videoPath, ".aes"))),
			}
			unlock2()
			return img, nil
		}
		// CFB 旧路径：不支持 seek，仅 offset=0 走 GetImg 兜底
		rc.Close()
		unlock()
		if offset == 0 {
			return im.GetImg(videoPath, opts...)
		}
		return nil, fmt.Errorf("encrypted file (CFB) not support get offset")
	}
	// log.Printf("load video: %s", videoPath)
	img := &Image{}
	var err error
	d, unlock := im.drive()
	defer unlock()
	img.Content, img.Size, err = d.DownloadWithOffset(videoPath, offset)
	if err != nil {
		return img, err
	}
	img.Path = videoPath
	if filepath.Ext(videoPath) == ".aes" {
		img.ContentType = util.ContentTypeByExtension(filepath.Ext(strings.TrimSuffix(videoPath, ".aes")))
	} else {
		img.ContentType = util.ContentTypeByExtension(filepath.Ext(videoPath))
	}
	// log.Printf("Live video path: %s", videoPath)
	// log.Printf("Content-Type: %s", img.ContentType)
	return img, nil
}

func (im *ImgManager) DeleteSingleImg(path string) error {
	if path == "" {
		return nil
	}
	d, unlock := im.drive()
	err := func() error {
		defer unlock()
		err := d.Delete(filepath.Join(defaultThumbnailDir, path))
		if err != nil {
			im.logger.Println("Error deleting thumbnail:", err)
		}
		parentDir := filepath.Base(filepath.Dir(filepath.ToSlash(path)))
		if strings.HasPrefix(parentDir, "live_") {
			d.Range(filepath.Dir(path), func(info fs.FileInfo) bool {
				err := d.Delete(filepath.Join(filepath.Dir(path), info.Name()))
				if err != nil {
					im.logger.Println("Error deleting live video:", err)
				}
				return true
			})
			err := d.Delete(filepath.Dir(path))
			if err != nil {
				im.logger.Println("Error deleting live video dir:", err)
			}
		}
		return d.Delete(path)
	}()
	if err == nil {
		im.noteDeleted(path)
	}
	return err
}

func (im *ImgManager) DeleteSingleImgAsync(path string) {
	if path != "" {
		im.actCh <- action{t: actDelete, path: path}
	}
}

func (im *ImgManager) DeleteImg(paths []string) {
	for _, path := range paths {
		if path != "" {
			im.DeleteSingleImg(path)
		}
	}
}

type dirInfo struct {
	date time.Time
	dir  string
}

type ImgInfo struct {
	Path        string
	Size        int64
	IsLivePhoto bool
	// Date 拍摄时间：目录库路径来自 DB 行（EXIF/导入推断，精确到秒）；
	// 扫描路径回退只有天粒度（目录名日期）。零值 = 未知。
	Date time.Time
}

func (im *ImgManager) RangeByDate(date time.Time, f func(info ImgInfo) bool) error {
	if im.rangeByCatalog(date, f) {
		return nil
	}
	d, unlock := im.drive()
	defer unlock()
	t := date
	if t.IsZero() {
		t = time.Now()
	}
	year, month, day := t.Date()
	dirInfos := make([]dirInfo, 0)
	yDir, err := im.listDir(d, ".")
	if err != nil {
		im.logger.Println("Error listing year dir:", err)
		return err
	}
	// sort.Sort(desc(yDir))
	// type 02
	for _, yinfo := range yDir {
		if len(yinfo.Name()) == 8 {
			dirDate, err := time.Parse("20060102", yinfo.Name())
			if err != nil {
				im.logger.Printf("Error parsing date: %s, %s", yinfo.Name(), err)
				continue
			}
			if !dirDate.After(date) {
				dirInfos = append(dirInfos, dirInfo{
					date: dirDate,
					dir:  yinfo.Name(),
				})
			}
		}
	}
	// type 01
	for _, yinfo := range yDir {
		if yinfo.Name() == "live" {
			continue
		}
		if !yinfo.IsDir() {
			continue
		}
		if len(yinfo.Name()) != 4 {
			continue
		}
		yNum, err := strconv.Atoi(yinfo.Name())
		if err != nil {
			continue
		}
		if yNum > year {
			continue
		}
		mDir, err := im.listDir(d, filepath.Base(yinfo.Name()))
		if err != nil {
			im.logger.Println("Error listing month dir:", err)
			continue
		}
		// sort.Sort(desc(mDir))
		for _, minfo := range mDir {
			if minfo.Name() == "live" {
				continue
			}
			if !minfo.IsDir() {
				continue
			}
			mNum, err := strconv.Atoi(minfo.Name())
			if err != nil {
				continue
			}
			if yNum == year && mNum > int(month) {
				continue
			}
			dDir, err := im.listDir(d, filepath.Join(yinfo.Name(), minfo.Name()))
			if err != nil {
				im.logger.Println("Error listing day dir:", err)
				continue
			}
			// sort.Sort(desc(dDir))
			for _, dinfo := range dDir {
				if !dinfo.IsDir() {
					continue
				}
				dNum, err := strconv.Atoi(dinfo.Name())
				if err != nil {
					continue
				}
				if yNum == year && mNum == int(month) && dNum > day {
					continue
				}
				dirPath := filepath.Join(yinfo.Name(), minfo.Name(), dinfo.Name())
				dirDate := time.Date(yNum, time.Month(mNum), dNum, 0, 0, 0, 0, time.Local)
				if !dirDate.After(date) {
					dirInfos = append(dirInfos, dirInfo{
						date: dirDate,
						dir:  dirPath,
					})
				}
			}
		}
	}

	sort.Sort(dirDesc(dirInfos))
	for _, dirInfo := range dirInfos {
		goOn := true
		d.Range(dirInfo.dir, func(info fs.FileInfo) bool {
			if info.IsDir() {
				if strings.HasPrefix(info.Name(), "live_") {
					d.Range(filepath.Join(dirInfo.dir, info.Name()), func(info2 fs.FileInfo) bool {
						if !util.IsVideo(info2.Name()) {
							goOn = f(ImgInfo{
								Path:        filepath.Join(dirInfo.dir, info.Name(), info2.Name()),
								Size:        info2.Size(),
								IsLivePhoto: true,
								Date:        dirInfo.date,
							})
						}
						return true
					})
				}
				return goOn
			}
			goOn = f(ImgInfo{
				Path:        filepath.Join(dirInfo.dir, info.Name()),
				Size:        info.Size(),
				IsLivePhoto: false,
				Date:        dirInfo.date,
			})
			return goOn
		})
		if !goOn {
			break
		}
	}
	return nil
}

// rangeByCatalog 用目录库服务列表请求。目录库不可用 / 未导入 /
// 首页查询失败时返回 false，调用方回退远端目录扫描（旧行为）——
// 保证没导入过的用户永远不会看到空相册。导入完成后（imported 标志）
// 才切 DB 读路径，避免部分导入的库把云端相册显示成残缺。
func (im *ImgManager) rangeByCatalog(date time.Time, f func(ImgInfo) bool) bool {
	c := im.ensureCatalog()
	if c == nil {
		return false
	}
	imported, err := c.Imported()
	if err != nil || !imported {
		return false
	}
	const chunk = 500
	offset := 0
	for {
		files, err := c.ListByDate(date, offset, chunk)
		if err != nil {
			im.logger.Println("Error listing catalog:", err)
			return offset == 0 // 首页失败→回退扫描；中途失败→保留已吐出的部分
		}
		for _, fi := range files {
			if !f(ImgInfo{Path: fi.Path, Size: fi.Size, IsLivePhoto: fi.IsLivePhoto, Date: fi.Date}) {
				return true
			}
		}
		if len(files) < chunk {
			return true
		}
		offset += chunk
	}
}

func (im *ImgManager) listDir(d StorageDrive, path string) ([]fs.FileInfo, error) {
	infos := make([]fs.FileInfo, 0)
	err := d.Range(path, func(info fs.FileInfo) bool {
		infos = append(infos, info)
		return true
	})
	return infos, err
}

// type asc []fs.FileInfo

// func (a asc) Len() int      { return len(a) }
// func (a asc) Swap(i, j int) { a[i], a[j] = a[j], a[i] }
// func (a asc) Less(i, j int) bool {
// 	yi, err := strconv.Atoi(a[i].Name())
// 	if err != nil {
// 		return false
// 	}
// 	yj, err := strconv.Atoi(a[j].Name())
// 	if err != nil {
// 		return true
// 	}
// 	return yi < yj
// }

type desc []fs.FileInfo

func (d desc) Len() int      { return len(d) }
func (d desc) Swap(i, j int) { d[i], d[j] = d[j], d[i] }
func (d desc) Less(i, j int) bool {
	yi, err := strconv.Atoi(d[i].Name())
	if err != nil {
		return false
	}
	yj, err := strconv.Atoi(d[j].Name())
	if err != nil {
		return true
	}
	return yi > yj
}

type dirDesc []dirInfo

func (d dirDesc) Len() int      { return len(d) }
func (d dirDesc) Swap(i, j int) { d[i], d[j] = d[j], d[i] }
func (d dirDesc) Less(i, j int) bool {
	return d[i].date.After(d[j].date)
}
