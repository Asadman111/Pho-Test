package catalog

import (
	"os"
	"path/filepath"
	"testing"
	"time"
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
	if imp.Start(drive, c) {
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

func TestImportRerunIsIdempotent(t *testing.T) {
	drive := &fakeDrive{root: t.TempDir()}
	mkFile(t, drive, filepath.Join("2007", "P1130001.JPG"), 10)
	mkFile(t, drive, filepath.Join("2021", "a.jpg"), 20)

	c, _ := newTestCatalog(t)
	imp := &Importer{}
	imp.Start(drive, c)
	waitImport(t, imp)

	// 重跑（对账语义）：行数不变
	imp2 := &Importer{}
	imp2.Start(drive, c)
	st := waitImport(t, imp2)
	if st.LastErr != "" {
		t.Fatalf("rerun error: %s", st.LastErr)
	}
	if n, _ := c.Count(); n != 2 {
		t.Fatalf("rows after rerun=%d, want 2", n)
	}
}
