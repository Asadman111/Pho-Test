package imgmanager

import (
	"bytes"
	"crypto/sha1"
	"encoding/hex"
	"io"
	"os"
	"path/filepath"
	"testing"
	"time"

	pb "github.com/fregie/img_syncer/proto"
	"github.com/fregie/img_syncer/server/catalog"
	"github.com/fregie/img_syncer/test/static"
)

// GetThumbnail 本地缓存优先：drive 是 UnimplementedDrive（远端必报错），
// 仍能取到导入期生成的缩略图 = 本地优先生效；穿越路径必须被拒绝。
func TestGetThumbnailPrefersLocalCache(t *testing.T) {
	dir := t.TempDir()
	im := NewImgManager(Option{WorkerNum: 1})
	defer im.Close()
	im.EnableCatalog(dir)
	id := "local|X:\\lib|"
	im.SetDriveID(id)

	// 按与 SetDriveID 相同的指纹规则摆放假缩略图
	sum := sha1.Sum([]byte(id))
	thumbDir := filepath.Join(dir, "thumbs", hex.EncodeToString(sum[:])[:16])
	if err := os.MkdirAll(filepath.Join(thumbDir, "2024"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(thumbDir, "2024", "a.jpg"),
		[]byte("fake-thumb-bytes"), 0o644); err != nil {
		t.Fatal(err)
	}

	img, err := im.GetThumbnail("2024/a.jpg")
	if err != nil {
		t.Fatal(err)
	}
	data, err := io.ReadAll(img.Content)
	img.Content.Close() // Windows 下不关句柄会锁住 TempDir 清理
	if err != nil {
		t.Fatal(err)
	}
	if string(data) != "fake-thumb-bytes" {
		t.Fatalf("content=%q, want fake-thumb-bytes", data)
	}

	// 穿越路径不得从本地缓存目录外取文件（会落到远端路径→报错）
	if _, err := im.GetThumbnail("../evil.jpg"); err == nil {
		t.Fatal("traversal path should not be served from local thumb cache")
	}
}

// 目录库接线：上传成功后本地目录库应写入对应行。
func TestUploadWritesCatalogRow(t *testing.T) {
	dir := t.TempDir()
	md := newMockDrive()
	im := NewImgManager(Option{WorkerNum: 1})
	defer im.Close()
	im.EnableCatalog(dir)
	im.dri = md

	err := im.Upload(
		bytes.NewReader(static.Pic1),
		int64(len(static.Pic1)),
		"IMG_0009.jpg",
		time.Date(2023, 1, 1, 10, 0, 0, 0, time.Local),
	)
	if err != nil {
		t.Fatal(err)
	}

	var uploaded string
	for p := range md.files {
		uploaded = p
	}
	c, err := catalog.Open(filepath.Join(dir, "catalog.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	files, err := c.ListByDate(time.Time{}, 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(files) != 1 {
		t.Fatalf("catalog rows=%d, want 1", len(files))
	}
	if files[0].Path != uploaded {
		t.Fatalf("catalog path=%q, want %q", files[0].Path, uploaded)
	}
	if files[0].Size != int64(len(static.Pic1)) {
		t.Fatalf("catalog size=%d, want %d", files[0].Size, len(static.Pic1))
	}
	if !files[0].Date.Equal(time.Date(2023, 1, 1, 10, 0, 0, 0, time.Local)) {
		t.Fatalf("catalog date=%v", files[0].Date)
	}
}

// 删除成功后目录行应同步移除。
func TestDeleteRemovesCatalogRow(t *testing.T) {
	dir := t.TempDir()
	md := newMockDrive()
	im := NewImgManager(Option{WorkerNum: 1})
	defer im.Close()
	im.EnableCatalog(dir)
	im.dri = md

	err := im.Upload(
		bytes.NewReader(static.Pic1),
		int64(len(static.Pic1)),
		"IMG_0010.jpg",
		time.Date(2023, 1, 1, 10, 0, 0, 0, time.Local),
	)
	if err != nil {
		t.Fatal(err)
	}
	var uploaded string
	for p := range md.files {
		uploaded = p
	}
	if err := im.DeleteSingleImg(uploaded); err != nil {
		t.Fatal(err)
	}

	c, err := catalog.Open(filepath.Join(dir, "catalog.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if n, _ := c.Count(); n != 0 {
		t.Fatalf("catalog rows=%d after delete, want 0", n)
	}
}

// 导入完成（imported 标志）后，RangeByDate 应走 DB 读路径：
// 即使文件已从 mock drive 移除，仍能列出来。
func TestRangeByDateUsesCatalogAfterImport(t *testing.T) {
	dir := t.TempDir()
	md := newMockDrive()
	im := NewImgManager(Option{WorkerNum: 1})
	defer im.Close()
	im.EnableCatalog(dir)
	im.dri = md

	err := im.Upload(bytes.NewReader(static.Pic1), int64(len(static.Pic1)), "IMG_0020.jpg",
		time.Date(2023, 1, 1, 10, 0, 0, 0, time.Local))
	if err != nil {
		t.Fatal(err)
	}
	// 模拟导入完成：另一个句柄打上 imported 标志
	c, err := catalog.Open(filepath.Join(dir, "catalog.db"))
	if err != nil {
		t.Fatal(err)
	}
	if err := c.MarkImported(); err != nil {
		t.Fatal(err)
	}
	c.Close()

	var key string
	for p := range md.files {
		key = p
	}
	delete(md.files, key) // 扫描路径将一无所获

	n := 0
	var gotDate time.Time
	im.RangeByDate(time.Time{}, func(info ImgInfo) bool {
		if info.Path != key {
			t.Errorf("path=%q, want %q", info.Path, key)
		}
		gotDate = info.Date
		n++
		return true
	})
	if n != 1 {
		t.Fatalf("DB path returned %d entries, want 1", n)
	}
	// DB 读路径必须携带目录库里的权威日期（EXIF/导入推断，精确到秒）
	if want := time.Date(2023, 1, 1, 10, 0, 0, 0, time.Local); !gotDate.Equal(want) {
		t.Fatalf("DB path date=%v, want %v", gotDate, want)
	}
}

// 扫描路径（未导入目录库）：ImgInfo.Date 回退为目录名日期（天粒度）。
func TestRangeByDateScanPathCarriesDate(t *testing.T) {
	im := NewImgManager(Option{WorkerNum: 1})
	defer im.Close()
	im.SetDirectoryType(pb.DirectoryType_DIRECTORY_TYPE_02)

	md := newMockDrive()
	md.rangeFiles["."] = []mockDirEntry{
		{name: "20230115", size: 0, isDir: true},
	}
	md.rangeFiles["20230115"] = []mockDirEntry{
		{name: "photo.jpg", size: 10, isDir: false},
	}
	im.dri = md

	var got time.Time
	// 注意：扫描路径的目录过滤用原始 date 参数（既有行为，零值会排除
	// 全部目录），故传显式日期；DB 路径无此问题（内部归一化零值→now）。
	im.RangeByDate(time.Date(2026, 1, 1, 0, 0, 0, 0, time.Local), func(info ImgInfo) bool {
		got = info.Date
		return false
	})
	// 目录名解析用 time.Parse（UTC），断言同口径
	if want := time.Date(2023, 1, 15, 0, 0, 0, 0, time.UTC); !got.Equal(want) {
		t.Fatalf("scan path date=%v, want %v", got, want)
	}
}

// 未导入 → 回退扫描路径（旧行为），保证不会显示残缺相册。
func TestRangeByDateFallsBackWithoutImport(t *testing.T) {
	dir := t.TempDir()
	md := newMockDrive()
	im := NewImgManager(Option{WorkerNum: 1})
	defer im.Close()
	im.EnableCatalog(dir)
	im.dri = md

	err := im.Upload(bytes.NewReader(static.Pic1), int64(len(static.Pic1)), "IMG_0021.jpg",
		time.Date(2023, 1, 1, 10, 0, 0, 0, time.Local))
	if err != nil {
		t.Fatal(err)
	}
	for p := range md.files {
		delete(md.files, p)
	}

	n := 0
	im.RangeByDate(time.Time{}, func(info ImgInfo) bool {
		n++
		return true
	})
	if n != 0 {
		t.Fatalf("not-imported fallback should scan (empty), got %d entries", n)
	}
}

// Live photo 的照片本体不写目录行（列表只认 live_ 目录里的视频），
// 视频行由 UploadLiveVideo 写入。
func TestLivePhotoOnlyVideoGetsRow(t *testing.T) {
	dir := t.TempDir()
	md := newMockDrive()
	im := NewImgManager(Option{WorkerNum: 1})
	defer im.Close()
	im.EnableCatalog(dir)
	im.dri = md

	err := im.Upload(bytes.NewReader(static.Pic1), int64(len(static.Pic1)),
		"IMG_0011.jpg", time.Date(2023, 1, 1, 10, 0, 0, 0, time.Local),
		IsLivePhoto(true))
	if err != nil {
		t.Fatal(err)
	}
	c, err := catalog.Open(filepath.Join(dir, "catalog.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	if n, _ := c.Count(); n != 0 {
		t.Fatalf("live photo body should not create a row, got %d", n)
	}
}
