package catalog

import (
	"fmt"
	"image"
	"image/jpeg"
	"image/png"
	"io"
	"io/fs"
	"mime"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"

	"github.com/fregie/img_syncer/server/util"
	"golang.org/x/image/draw"
)

// Importer 递归扫描远端目录树，把文件位置写入目录库（导入/对账）。
//
// 日期推断优先级：文件名 > 目录名（由深到浅）> 文件 mtime。
// 不下载文件、不解析 EXIF——对几万张的库这是几十 GB 的流量，
// 不值得为日期精度付出。
//
// ponytail: 精度上限是"文件名/目录名里的日期"。相机原始文件名
// （IMG_0001.JPG 且目录无日期）只能落到 mtime。升级路径：对推断
// 失败的少数文件按需下载前 64KB 解析 EXIF。
type Importer struct {
	mu       sync.Mutex
	running  bool
	done     bool
	lastErr  string
	scanned  int64
	inserted int64
	failed   int64
	thumbs   int64 // 成功生成的缩略图数
}

// ImportStatus 是导入进度快照，供 HTTP 状态接口轮询。
type ImportStatus struct {
	Running  bool   `json:"running"`
	Done     bool   `json:"done"`
	Scanned  int64  `json:"scanned"`
	Inserted int64  `json:"inserted"`
	Failed   int64  `json:"failed"`
	Thumbs   int64  `json:"thumbs"`
	LastErr  string `json:"lastErr,omitempty"`
}

// Start 异步开始一次导入扫描。已有扫描在跑时返回 true（不重复启动）。
// 重复运行是安全的：upsert 按 path 主键覆盖，可当对账用。
//
// thumbDir 非空时为图片生成缩略图（本地缓存目录，写不进照片库）；
// 为空则只建索引（旧行为）。
func (imp *Importer) Start(d Drive, c *Catalog, thumbDir string) bool {
	imp.mu.Lock()
	if imp.running {
		imp.mu.Unlock()
		return true
	}
	imp.running = true
	imp.done = false
	imp.lastErr = ""
	imp.scanned, imp.inserted, imp.failed, imp.thumbs = 0, 0, 0, 0
	imp.mu.Unlock()

	go func() {
		err := imp.run(d, c, thumbDir)
		imp.mu.Lock()
		imp.running = false
		if err != nil {
			imp.lastErr = err.Error()
		} else {
			imp.done = true
		}
		imp.mu.Unlock()
	}()
	return false
}

// Status 返回进度快照。
func (imp *Importer) Status() ImportStatus {
	imp.mu.Lock()
	defer imp.mu.Unlock()
	return ImportStatus{
		Running: imp.running, Done: imp.done,
		Scanned: imp.scanned, Inserted: imp.inserted,
		Failed: imp.failed, Thumbs: imp.thumbs, LastErr: imp.lastErr,
	}
}

func (imp *Importer) run(d Drive, c *Catalog, thumbDir string) error {
	batch := make([]File, 0, 500)
	flush := func() {
		if len(batch) == 0 {
			return
		}
		n := int64(len(batch))
		err := c.UpsertBatch(batch)
		imp.mu.Lock()
		if err != nil {
			imp.failed += n
			imp.lastErr = err.Error()
		} else {
			imp.inserted += n
		}
		imp.mu.Unlock()
		batch = batch[:0]
	}

	// 缩略图 worker 池：扫描 goroutine 只投喂任务，解码/缩放/写盘在
	// worker 里做——UI 与导入互不阻塞（immich 同款"生成与加载分离"）。
	// thumbDir 为空时不启用。
	jobs := make(chan thumbJob, 64)
	var wg sync.WaitGroup
	if thumbDir != "" {
		for i := 0; i < thumbWorkers; i++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				imp.thumbWorker(d, thumbDir, jobs)
			}()
		}
	}
	scanErr := imp.walk(d, ".", &batch, flush, thumbDir, jobs)
	flush()
	close(jobs)
	// 缩略图全部落盘后才置 imported：UI 不会看到"就绪"却缺图的状态
	wg.Wait()
	if scanErr != nil {
		return scanErr
	}
	return c.MarkImported()
}

func (imp *Importer) walk(d Drive, dir string, batch *[]File, flush func(), thumbDir string, jobs chan<- thumbJob) error {
	return d.Range(dir, func(info fs.FileInfo) bool {
		name := info.Name()
		if info.IsDir() {
			// .thumbnail / .pho 是派生数据与目录库自身，不进库
			if name == defaultThumbnailDirName || name == cloudDir {
				return true
			}
			sub := filepath.Join(dir, name)
			// live_ 目录里只有视频是规范行（与 RangeByDate 语义一致），
			// 照片本体跳过，避免幽灵条目。
			liveDir := strings.HasPrefix(name, "live_")
			if err := imp.walkLiveAware(d, sub, liveDir, batch, flush, thumbDir, jobs); err != nil {
				imp.mu.Lock()
				imp.failed++
				imp.lastErr = err.Error()
				imp.mu.Unlock()
			}
			return true
		}
		imp.mu.Lock()
		imp.scanned++
		imp.mu.Unlock()
		p := filepath.Join(dir, name)
		// 日期优先级：EXIF > 文件名/目录名 > mtime；orientation 供缩略图旋转
		date := InferDate(p, info.ModTime())
		if isImageName(name) {
			t, hasDate, o := exifInfo(d, p)
			if hasDate {
				date = t
			}
			if thumbDir != "" {
				// 已存在的缩略图跳过（重导入幂等）；stat 在本地盘，廉价
				if _, err := os.Stat(filepath.Join(thumbDir, filepath.FromSlash(p))); err != nil {
					jobs <- thumbJob{rel: p, name: name, orientation: o}
				}
			}
		}
		*batch = append(*batch, File{
			Path:        p,
			Name:        name,
			Date:        date,
			Size:        info.Size(),
			ContentType: mime.TypeByExtension(strings.TrimSuffix(filepath.Ext(name), ".aes")),
		})
		if len(*batch) >= 500 {
			flush()
		}
		return true
	})
}

// exifProbeBytes 只读文件头部解 EXIF：JPEG/PNG 的 EXIF 段都在前 64KB 内，
// 256KB 留足余量。
const exifProbeBytes = 256 << 10

// exifInfo 从文件头部提取拍摄时间（DateTimeOriginal > CreateDate >
// DateTime）与方向标签。只用于图片；视频 go-exif 解不了容器元数据，
// 走 InferDate 回退。
//
// ponytail: 云盘 drive 上这是每文件一次 Range 请求（贵）；本地 Drive
// 廉价。云端导入入口已按产品决策移除，后端保留。
func exifInfo(d Drive, p string) (date time.Time, hasDate bool, orientation int) {
	rc, _, err := d.DownloadWithOffset(p, 0)
	if err != nil {
		return time.Time{}, false, 0
	}
	defer rc.Close()
	head, err := io.ReadAll(io.LimitReader(rc, exifProbeBytes))
	if err != nil || len(head) == 0 {
		return time.Time{}, false, 0
	}
	md, err := util.GetImageMetadata(head)
	if err != nil {
		return time.Time{}, false, 0
	}
	for _, s := range []string{md.DateTimeOriginal, md.CreateDate, md.Datetime} {
		if t, err := time.ParseInLocation("2006:01:02 15:04:05", s, time.Local); err == nil {
			return t, true, md.Orientation
		}
	}
	// 日期缺失时方向仍有用（缩略图旋转不依赖日期）
	return time.Time{}, false, md.Orientation
}

// ── 缩略图生成 ────────────────────────────────────────────────────

const (
	thumbMaxSize = 500 // 与 imgmanager 默认缩略图规格一致
	thumbWorkers = 4   // ponytail: 固定并发；万级库若太慢按磁盘/CPU 调整
)

type thumbJob struct {
	rel         string // drive 相对路径
	name        string
	orientation int // EXIF Orientation（0/1 = 正常）
}

func (imp *Importer) thumbWorker(d Drive, thumbDir string, jobs <-chan thumbJob) {
	for j := range jobs {
		// 损坏文件/不支持格式：静默跳过，UI 用占位图兜底，不阻塞导入
		if err := imp.genThumb(d, thumbDir, j); err == nil {
			imp.mu.Lock()
			imp.thumbs++
			imp.mu.Unlock()
		}
	}
}

func (imp *Importer) genThumb(d Drive, thumbDir string, j thumbJob) error {
	rc, _, err := d.Download(j.rel)
	if err != nil {
		return err
	}
	defer rc.Close()

	ext := strings.ToLower(filepath.Ext(j.name))
	var src image.Image
	switch ext {
	case ".jpg", ".jpeg":
		src, err = jpeg.Decode(rc)
	case ".png":
		src, err = png.Decode(rc)
	default:
		return fmt.Errorf("unsupported thumbnail source: %s", j.name)
	}
	if err != nil {
		return err
	}

	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	if w < 1 || h < 1 {
		return fmt.Errorf("empty image: %s", j.name)
	}
	// 等比缩到 thumbMaxSize 内（整数运算）
	tw, th := w, h
	if w > thumbMaxSize && w >= h {
		tw, th = thumbMaxSize, h*thumbMaxSize/w
	} else if h > thumbMaxSize {
		tw, th = w*thumbMaxSize/h, thumbMaxSize
	}
	if tw < 1 {
		tw = 1
	}
	if th < 1 {
		th = 1
	}
	// EXIF 方向 5-8 需要交换宽高
	if j.orientation >= 5 {
		tw, th = th, tw
	}
	dst := image.NewRGBA(image.Rect(0, 0, tw, th))
	draw.ApproxBiLinear.Scale(dst, dst.Bounds(), src, src.Bounds(), draw.Src, nil)
	if o := j.orientation; o >= 2 && o <= 8 {
		dst = rotatePixels(dst, o)
	}

	out := filepath.Join(thumbDir, filepath.FromSlash(j.rel))
	if err := os.MkdirAll(filepath.Dir(out), 0o755); err != nil {
		return err
	}
	tmp := out + ".tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	var encErr error
	if ext == ".png" {
		encErr = png.Encode(f, dst)
	} else {
		encErr = jpeg.Encode(f, dst, &jpeg.Options{Quality: 82})
	}
	f.Close()
	if encErr != nil {
		os.Remove(tmp) //nolint:errcheck
		return encErr
	}
	if err := os.Rename(tmp, out); err != nil {
		os.Remove(tmp) //nolint:errcheck
		return err
	}
	return nil
}

// rotatePixels 按 EXIF Orientation（2-8）旋转已缩放的图。
// 500px 级缩略图逐像素映射，耗时毫秒级。
func rotatePixels(src *image.RGBA, o int) *image.RGBA {
	b := src.Bounds()
	w, h := b.Dx(), b.Dy()
	outW, outH := w, h
	if o >= 5 {
		outW, outH = h, w
	}
	out := image.NewRGBA(image.Rect(0, 0, outW, outH))
	for dy := 0; dy < outH; dy++ {
		for dx := 0; dx < outW; dx++ {
			var sx, sy int
			switch o {
			case 2:
				sx, sy = w-1-dx, dy // 水平镜像
			case 3:
				sx, sy = w-1-dx, h-1-dy // 180°
			case 4:
				sx, sy = dx, h-1-dy // 垂直镜像
			case 5:
				sx, sy = dy, dx // 沿主对角线翻转
			case 6:
				sx, sy = dy, h-1-dx // 顺时针 90°
			case 7:
				sx, sy = w-1-dy, h-1-dx // 沿副对角线翻转
			case 8:
				sx, sy = w-1-dy, dx // 逆时针 90°
			default:
				continue
			}
			out.Set(dx, dy, src.At(sx, sy))
		}
	}
	return out
}

func isImageName(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".jpg", ".jpeg", ".png":
		return true
	}
	return false
}

// walkLiveAware 对 live_ 目录只收集视频，其他目录正常收集。
// 视频不生成缩略图（取帧需要 ffmpeg，超出 v1 范围；UI 用占位图兜底）。
func (imp *Importer) walkLiveAware(d Drive, dir string, liveDir bool, batch *[]File, flush func(), thumbDir string, jobs chan<- thumbJob) error {
	if !liveDir {
		return imp.walk(d, dir, batch, flush, thumbDir, jobs)
	}
	return d.Range(dir, func(info fs.FileInfo) bool {
		if info.IsDir() {
			return true
		}
		if !isVideoName(info.Name()) {
			return true
		}
		imp.mu.Lock()
		imp.scanned++
		imp.mu.Unlock()
		p := filepath.Join(dir, info.Name())
		*batch = append(*batch, File{
			Path: p, Name: info.Name(),
			Date:        InferDate(p, info.ModTime()),
			Size:        info.Size(),
			ContentType: mime.TypeByExtension(filepath.Ext(info.Name())),
			IsLivePhoto: true,
		})
		if len(*batch) >= 500 {
			flush()
		}
		return true
	})
}

const defaultThumbnailDirName = ".thumbnail"

var (
	reDateFull = regexp.MustCompile(`^(\d{4})[-.]?(\d{2})[-.]?(\d{2})(?:[-_T]?(\d{2})(\d{2})(\d{2}))?`)
	reYearOnly = regexp.MustCompile(`^(\d{4})$`)
)

// InferDate 从相对路径推断拍摄日期：文件名（去扩展名）优先，
// 然后由深到浅扫目录段，全部落空用 modTime。
func InferDate(relPath string, modTime time.Time) time.Time {
	segments := strings.Split(filepath.ToSlash(relPath), "/")
	cands := make([]string, 0, len(segments)+1)
	base := segments[len(segments)-1]
	if i := strings.LastIndex(base, "."); i > 0 {
		base = base[:i]
	}
	cands = append(cands, base)
	for i := len(segments) - 2; i >= 0; i-- {
		cands = append(cands, segments[i])
	}
	for _, s := range cands {
		if t, ok := parseDay(s); ok {
			return t
		}
	}
	for _, s := range cands {
		if t, ok := parseYear(s); ok {
			return t
		}
	}
	return modTime
}

// parseDay 匹配 YYYYMMDD / YYYY-MM-DD / YYYY.MM.DD（可带时分秒）。
func parseDay(s string) (time.Time, bool) {
	m := reDateFull.FindStringSubmatch(s)
	if m == nil {
		return time.Time{}, false
	}
	y, mo, d := atoi(m[1]), atoi(m[2]), atoi(m[3])
	if mo < 1 || mo > 12 || d < 1 || d > 31 {
		return time.Time{}, false
	}
	hh, mm, ss := 0, 0, 0
	if m[4] != "" {
		hh, mm, ss = atoi(m[4]), atoi(m[5]), atoi(m[6])
		if hh > 23 || mm > 59 || ss > 59 {
			return time.Time{}, false
		}
	}
	return time.Date(y, time.Month(mo), d, hh, mm, ss, 0, time.Local), true
}

// parseYear 只认独立的 4 位年份段（如 2007/、2021/），落到当年 1 月 1 日。
func parseYear(s string) (time.Time, bool) {
	m := reYearOnly.FindStringSubmatch(s)
	if m == nil {
		return time.Time{}, false
	}
	y := atoi(m[1])
	if y < 1970 || y > 2100 {
		return time.Time{}, false
	}
	return time.Date(y, 1, 1, 0, 0, 0, 0, time.Local), true
}

func atoi(s string) int {
	n := 0
	for _, ch := range s {
		if ch < '0' || ch > '9' {
			return -1
		}
		n = n*10 + int(ch-'0')
	}
	return n
}

func isVideoName(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".mp4", ".mov", ".avi", ".mkv", ".3gp", ".webm", ".m4v":
		return true
	}
	return false
}
