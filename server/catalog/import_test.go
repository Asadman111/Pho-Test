package catalog

import (
	"bytes"
	"image"
	"image/color"
	"os"
	"path/filepath"
	"testing"
	"time"

	"image/jpeg"

	"github.com/fregie/img_syncer/test/static"
)

func TestInferDate(t *testing.T) {
	mod := time.Date(2020, 1, 1, 0, 0, 0, 0, time.Local)
	d := func(y int, mo time.Month, day, hh, mm, ss int) time.Time {
		return time.Date(y, mo, day, hh, mm, ss, 0, time.Local)
	}
	cases := []struct {
		path string
		want time.Time
	}{
		// 用户存量库的真实形态
		{filepath.Join("2007", "P1130001.JPG"), d(2007, 1, 1, 0, 0, 0)},                // 仅年份目录
		{filepath.Join("2021", "2021.01.23-永泰云顶", "a.jpg"), d(2021, 1, 23, 0, 0, 0)},   // 行程目录
		{filepath.Join("2024-07-02", "20220702_100940.JPG"), d(2022, 7, 2, 10, 9, 40)}, // 文件名优先于目录
		{filepath.Join("Sony Pictures", "IMG_1234.JPG"), mod},                          // 无日期线索 → mtime
		{filepath.Join("20240718", "photo_0718.jpg"), d(2024, 7, 18, 0, 0, 0)},         // type-02 目录
		{filepath.Join("2024", "2024.10.07-西禅古寺", "b.MOV"), d(2024, 10, 7, 0, 0, 0)},   // 年+月日目录
		{filepath.Join("2024-13-99", "bad.jpg"), mod},                                  // 非法月日 → 拒绝
		{filepath.Join("Wechat", "20230801", "wx.jpg"), d(2023, 8, 1, 0, 0, 0)},        // 中间层日期目录
	}
	for _, c := range cases {
		if got := InferDate(c.path, mod); !got.Equal(c.want) {
			t.Errorf("InferDate(%q) = %v, want %v", c.path, got, c.want)
		}
	}
}

func mkFile(t *testing.T, drive *fakeDrive, p string, size int) {
	t.Helper()
	full := drive.full(p)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, make([]byte, size), 0o644); err != nil {
		t.Fatal(err)
	}
}

func waitImport(t *testing.T, imp *Importer) ImportStatus {
	t.Helper()
	deadline := time.Now().Add(10 * time.Second)
	for time.Now().Before(deadline) {
		st := imp.Status()
		if !st.Running {
			return st
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatal("import timed out")
	return ImportStatus{}
}

func TestImportWalksTree(t *testing.T) {
	drive := &fakeDrive{root: t.TempDir()}
	// 模拟用户存量库：年份目录、行程相册、Pho 日期目录、来源目录、live_ 目录
	mkFile(t, drive, filepath.Join("2007", "P1130001.JPG"), 10)
	mkFile(t, drive, filepath.Join("2021", "2021.01.23-永泰云顶", "a.jpg"), 20)
	mkFile(t, drive, filepath.Join("2024-07-02", "20220702_100940.JPG"), 30)
	mkFile(t, drive, filepath.Join("Sony Pictures", "IMG_1234.JPG"), 40)
	mkFile(t, drive, filepath.Join(".thumbnail", "2007", "P1130001.JPG"), 5) // 派生数据，跳过
	mkFile(t, drive, filepath.Join(".pho", "catalog.db"), 6)                 // 目录库自身，跳过
	liveDir := filepath.Join("2024-07-02", "live_IMG_9")
	mkFile(t, drive, filepath.Join(liveDir, "clip.MOV"), 50)  // live_ 目录只收视频
	mkFile(t, drive, filepath.Join(liveDir, "IMG_9.jpg"), 51) // 照片本体跳过

	c, _ := newTestCatalog(t)
	imp := &Importer{}
	if imp.Start(drive, c, "") {
		t.Fatal("unexpected already-running")
	}
	st := waitImport(t, imp)
	if st.LastErr != "" {
		t.Fatalf("import error: %s", st.LastErr)
	}
	if !st.Done {
		t.Fatal("import not marked done")
	}
	if st.Scanned != 5 || st.Inserted != 5 || st.Failed != 0 {
		t.Fatalf("status=%+v, want scanned/inserted=5 failed=0", st)
	}
	if n, _ := c.Count(); n != 5 {
		t.Fatalf("rows=%d, want 5", n)
	}
	imported, err := c.Imported()
	if err != nil || !imported {
		t.Fatalf("imported=%v err=%v", imported, err)
	}
	if !c.Dirty() {
		t.Fatal("MarkImported should leave the db dirty for push")
	}

	// 抽查行内容与日期
	files, err := c.ListByDate(time.Time{}, 0, 10)
	if err != nil {
		t.Fatal(err)
	}
	byPath := make(map[string]File, len(files))
	for _, f := range files {
		byPath[f.Path] = f
	}
	j := filepath.Join
	if f, ok := byPath[j("2007", "P1130001.JPG")]; !ok {
		t.Error("2007 photo missing")
	} else if !f.Date.Equal(time.Date(2007, 1, 1, 0, 0, 0, 0, time.Local)) {
		t.Errorf("2007 date=%v", f.Date)
	}
	if f, ok := byPath[j("2021", "2021.01.23-永泰云顶", "a.jpg")]; !ok {
		t.Error("trip photo missing")
	} else if !f.Date.Equal(time.Date(2021, 1, 23, 0, 0, 0, 0, time.Local)) {
		t.Errorf("trip date=%v", f.Date)
	}
	if f, ok := byPath[j("2024-07-02", "20220702_100940.JPG")]; !ok {
		t.Error("pho-format photo missing")
	} else if !f.Date.Equal(time.Date(2022, 7, 2, 10, 9, 40, 0, time.Local)) {
		t.Errorf("filename date=%v", f.Date)
	}
	if f, ok := byPath[j(liveDir, "clip.MOV")]; !ok {
		t.Error("live video missing")
	} else if !f.IsLivePhoto {
		t.Error("live video should be flagged IsLivePhoto")
	}
	if _, ok := byPath[j(liveDir, "IMG_9.jpg")]; ok {
		t.Error("live photo body should not be imported")
	}
	if _, ok := byPath[j(".thumbnail", "2007", "P1130001.JPG")]; ok {
		t.Error(".thumbnail must be skipped")
	}
	if _, ok := byPath[j(".pho", "catalog.db")]; ok {
		t.Error(".pho must be skipped")
	}
}

// EXIF 日期提取：fixture 内嵌 DateTimeOriginal=2022:11:08 12:34:36，
// 必须压过文件 mtime（≈导入时间）——这正是用户报告的"以导入时间入库"问题。
func TestImportExtractsExifDate(t *testing.T) {
	drive := &fakeDrive{root: t.TempDir()}
	p := filepath.Join("Sony Pictures", "pic.jpg")
	full := drive.full(p)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, static.Pic1, 0o644); err != nil {
		t.Fatal(err)
	}

	c, _ := newTestCatalog(t)
	imp := &Importer{}
	imp.Start(drive, c, "")
	st := waitImport(t, imp)
	if st.LastErr != "" {
		t.Fatalf("import error: %s", st.LastErr)
	}

	files, err := c.ListByDate(time.Time{}, 0, 10)
	if err != nil || len(files) != 1 {
		t.Fatalf("files=%d err=%v", len(files), err)
	}
	want := time.Date(2022, 11, 8, 12, 34, 36, 0, time.Local)
	if !files[0].Date.Equal(want) {
		t.Fatalf("date=%v, want EXIF %v (mtime fallback would be ~now)", files[0].Date, want)
	}
}

// 缩略图生成：800x600 源图应等比缩到 500x375 写入 thumbDir。
func TestImportGeneratesThumbs(t *testing.T) {
	drive := &fakeDrive{root: t.TempDir()}
	srcImg := image.NewRGBA(image.Rect(0, 0, 800, 600))
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, srcImg, nil); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join("2024", "big.jpg")
	full := drive.full(p)
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(full, buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}

	thumbDir := t.TempDir()
	c, _ := newTestCatalog(t)
	imp := &Importer{}
	imp.Start(drive, c, thumbDir)
	st := waitImport(t, imp)
	if st.LastErr != "" {
		t.Fatalf("import error: %s", st.LastErr)
	}
	if st.Thumbs != 1 {
		t.Fatalf("thumbs=%d, want 1", st.Thumbs)
	}

	f, err := os.Open(filepath.Join(thumbDir, filepath.FromSlash(p)))
	if err != nil {
		t.Fatalf("thumb not generated: %v", err)
	}
	defer f.Close()
	img, _, err := image.Decode(f)
	if err != nil {
		t.Fatal(err)
	}
	b := img.Bounds()
	if b.Dx() != 500 || b.Dy() != 375 {
		t.Fatalf("thumb size=%dx%d, want 500x375", b.Dx(), b.Dy())
	}
}

// 重导入幂等：已有缩略图不重复生成（thumbs 计数为 0）。
func TestImportSkipsExistingThumbs(t *testing.T) {
	drive := &fakeDrive{root: t.TempDir()}
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, image.NewRGBA(image.Rect(0, 0, 10, 10)), nil); err != nil {
		t.Fatal(err)
	}
	p := filepath.Join("a.jpg")
	if err := os.WriteFile(drive.full(p), buf.Bytes(), 0o644); err != nil {
		t.Fatal(err)
	}
	thumbDir := t.TempDir()

	c, _ := newTestCatalog(t)
	imp := &Importer{}
	imp.Start(drive, c, thumbDir)
	waitImport(t, imp)

	imp2 := &Importer{}
	imp2.Start(drive, c, thumbDir)
	st := waitImport(t, imp2)
	if st.Thumbs != 0 {
		t.Fatalf("rerun thumbs=%d, want 0 (existing skipped)", st.Thumbs)
	}
}

func TestRotatePixelsOrientation6(t *testing.T) {
	// 用显式 RGBA 字面量而非 color.White：Go 1.26 起该常量是
	// color.Gray16 类型，与 RGBA 像素直接比较永不相等。
	white := color.RGBA{R: 255, G: 255, B: 255, A: 255}
	src := image.NewRGBA(image.Rect(0, 0, 2, 3)) // w=2 h=3
	src.Set(1, 0, white)
	// 顺时针 90°：src(x,y) → dst(h-1-y, x) = (2, 1)
	dst := rotatePixels(src, 6)
	if dst.Bounds().Dx() != 3 || dst.Bounds().Dy() != 2 {
		t.Fatalf("dims=%v, want 3x2", dst.Bounds())
	}
	if got := dst.At(2, 1); got != white {
		t.Fatalf("pixel at (2,1) = %v (%T), want white RGBA", got, got)
	}
}

func TestImportRerunIsIdempotent(t *testing.T) {
	drive := &fakeDrive{root: t.TempDir()}
	mkFile(t, drive, filepath.Join("2007", "P1130001.JPG"), 10)
	mkFile(t, drive, filepath.Join("2021", "a.jpg"), 20)

	c, _ := newTestCatalog(t)
	imp := &Importer{}
	imp.Start(drive, c, "")
	waitImport(t, imp)

	// 重跑（对账语义）：行数不变
	imp2 := &Importer{}
	imp2.Start(drive, c, "")
	st := waitImport(t, imp2)
	if st.LastErr != "" {
		t.Fatalf("rerun error: %s", st.LastErr)
	}
	if n, _ := c.Count(); n != 2 {
		t.Fatalf("rows after rerun=%d, want 2", n)
	}
}
