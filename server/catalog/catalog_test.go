package catalog

import (
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"
)

// fakeDrive 用本地目录模拟 StorageDrive，避免单测依赖 Docker 容器。
type fakeDrive struct{ root string }

func (f *fakeDrive) full(p string) string {
	return filepath.Join(f.root, filepath.FromSlash(p))
}

func (f *fakeDrive) Upload(p string, r io.ReadCloser, _ int64, _ time.Time) error {
	defer r.Close()
	data, err := io.ReadAll(r)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(f.full(p)), 0o755); err != nil {
		return err
	}
	return os.WriteFile(f.full(p), data, 0o644)
}

func (f *fakeDrive) IsExist(p string) (bool, error) {
	_, err := os.Stat(f.full(p))
	if os.IsNotExist(err) {
		return false, nil
	}
	return err == nil, err
}

func (f *fakeDrive) Download(p string) (io.ReadCloser, int64, error) {
	fi, err := os.Stat(f.full(p))
	if err != nil {
		return nil, 0, err
	}
	r, err := os.Open(f.full(p))
	if err != nil {
		return nil, 0, err
	}
	return r, fi.Size(), nil
}

func (f *fakeDrive) DownloadWithOffset(p string, offset int64) (io.ReadCloser, int64, error) {
	fi, err := os.Stat(f.full(p))
	if err != nil {
		return nil, 0, err
	}
	r, err := os.Open(f.full(p))
	if err != nil {
		return nil, 0, err
	}
	if _, err := r.Seek(offset, io.SeekStart); err != nil {
		r.Close()
		return nil, 0, err
	}
	return r, fi.Size(), nil
}

func (f *fakeDrive) Range(dir string, deal func(fs.FileInfo) bool) error {
	entries, err := os.ReadDir(f.full(dir))
	if err != nil {
		return err
	}
	for _, e := range entries {
		info, err := e.Info()
		if err != nil {
			return err
		}
		if !deal(info) {
			break
		}
	}
	return nil
}

func newTestCatalog(t *testing.T) (*Catalog, string) {
	t.Helper()
	local := filepath.Join(t.TempDir(), "catalog.db")
	c, err := Open(local)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { c.Close() })
	return c, local
}

func sampleFiles() []File {
	base := time.Date(2024, 7, 2, 10, 0, 0, 0, time.Local)
	return []File{
		{Path: "2024-07-02/a.jpg", Name: "a.jpg", Date: base, Size: 100, ContentType: "image/jpeg", OriginID: "id-a"},
		{Path: "2024-07-01/b.JPG", Name: "b.JPG", Date: base.AddDate(0, 0, -1), Size: 200, OriginID: "id-b"},
		{Path: "Sony Pictures/c.MOV", Name: "c.MOV", Date: base.AddDate(0, 0, -2), Size: 300, ContentType: "video/quicktime", IsLivePhoto: true, Album: "trip"},
	}
}

func TestUpsertListDelete(t *testing.T) {
	c, _ := newTestCatalog(t)
	if err := c.UpsertBatch(sampleFiles()); err != nil {
		t.Fatal(err)
	}
	if !c.Dirty() {
		t.Fatal("expected dirty after upsert")
	}
	n, err := c.Count()
	if err != nil || n != 3 {
		t.Fatalf("count=%d err=%v", n, err)
	}

	// 全量：日期倒序
	all, err := c.ListByDate(time.Time{}, 0, 10)
	if err != nil || len(all) != 3 {
		t.Fatalf("list=%d err=%v", len(all), err)
	}
	if all[0].Path != "2024-07-02/a.jpg" || !all[2].IsLivePhoto || all[2].Album != "trip" {
		t.Fatalf("unexpected order/content: %+v", all)
	}

	// 分页 + 日期上界（对齐 RangeByDate 语义：date <= t）
	page, err := c.ListByDate(time.Date(2024, 7, 1, 23, 59, 59, 0, time.Local), 1, 10)
	if err != nil || len(page) != 1 || page[0].Path != "Sony Pictures/c.MOV" {
		t.Fatalf("page=%+v err=%v", page, err)
	}

	// upsert 同 path 覆盖而不是重复
	files := sampleFiles()
	files[0].Size = 999
	if err := c.UpsertBatch(files); err != nil {
		t.Fatal(err)
	}
	if n, _ := c.Count(); n != 3 {
		t.Fatalf("count after upsert=%d, want 3", n)
	}

	ok, err := c.HasOrigin("id-a")
	if err != nil || !ok {
		t.Fatalf("HasOrigin=%v err=%v", ok, err)
	}
	if err := c.Delete("2024-07-02/a.jpg"); err != nil {
		t.Fatal(err)
	}
	if n, _ := c.Count(); n != 2 {
		t.Fatalf("count after delete=%d", n)
	}
}

func TestDirtyPersistsAcrossReopen(t *testing.T) {
	c, local := newTestCatalog(t)
	if err := c.Upsert(sampleFiles()[0]); err != nil {
		t.Fatal(err)
	}
	if err := c.Close(); err != nil {
		t.Fatal(err)
	}
	c2, err := Open(local)
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	if !c2.Dirty() {
		t.Fatal("dirty flag lost across reopen")
	}
}

func TestPushPullRoundTrip(t *testing.T) {
	drive := &fakeDrive{root: t.TempDir()}
	c, _ := newTestCatalog(t)
	if err := c.UpsertBatch(sampleFiles()); err != nil {
		t.Fatal(err)
	}
	if err := c.Push(drive); err != nil {
		t.Fatal(err)
	}
	if c.Dirty() {
		t.Fatal("expected clean after push")
	}
	if ok, _ := drive.IsExist(cloudPath(cloudDB)); !ok {
		t.Fatal("cloud catalog.db missing after push")
	}
	// 干净库重复推送是 no-op
	if err := c.Push(drive); err != nil {
		t.Fatal(err)
	}

	// 新设备：Pull 到另一个本地路径后行数一致
	other := filepath.Join(t.TempDir(), "catalog.db")
	if err := Pull(drive, other); err != nil {
		t.Fatal(err)
	}
	c2, err := Open(other)
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	if c2.Dirty() {
		t.Fatal("pulled catalog should be clean (dirty flag must not live inside the db)")
	}
	if n, _ := c2.Count(); n != 3 {
		t.Fatalf("pulled count=%d, want 3", n)
	}
	ok, err := c2.HasOrigin("id-b")
	if err != nil || !ok {
		t.Fatalf("pulled HasOrigin=%v err=%v", ok, err)
	}
}

func TestPullBothInvalidSelfHeals(t *testing.T) {
	drive := &fakeDrive{root: t.TempDir()}
	c, local := newTestCatalog(t)
	if err := c.UpsertBatch(sampleFiles()); err != nil {
		t.Fatal(err)
	}
	if err := c.Push(drive); err != nil {
		t.Fatal(err)
	}
	// 再推一次让 prev 存在，然后把云端两份都写坏
	if err := c.Upsert(File{Path: "x/4.jpg", Name: "4.jpg", Date: time.Now(), Size: 1}); err != nil {
		t.Fatal(err)
	}
	if err := c.Push(drive); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{cloudDB, cloudPrevDB} {
		if err := os.WriteFile(drive.full(cloudPath(name)), []byte("garbage"), 0o644); err != nil {
			t.Fatal(err)
		}
	}

	// Pull 不再报错：本地完好则保留并标 dirty，等下次推送覆盖云端
	if err := Pull(drive, local); err != nil {
		t.Fatalf("pull should self-heal, got: %v", err)
	}
	if _, err := os.Stat(local + dirtySuffix); err != nil {
		t.Fatal("dirty flag not set after self-heal")
	}
	if n, _ := c.Count(); n != 4 {
		t.Fatalf("local rows=%d, want 4 (local db must survive)", n)
	}

	// 模拟重启：新句柄读到 dirty，推送修复云端
	c2, err := Open(local)
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	if !c2.Dirty() {
		t.Fatal("reopened catalog should be dirty")
	}
	if err := c2.Push(drive); err != nil {
		t.Fatal(err)
	}
	data, err := downloadAll(drive, cloudDB)
	if err != nil {
		t.Fatal(err)
	}
	if !validDBBytes(data) {
		t.Fatal("cloud db not repaired after re-push")
	}
}

func TestPushBacksUpPrev(t *testing.T) {
	drive := &fakeDrive{root: t.TempDir()}
	c1, _ := newTestCatalog(t)
	if err := c1.Upsert(sampleFiles()[0]); err != nil {
		t.Fatal(err)
	}
	if err := c1.Push(drive); err != nil {
		t.Fatal(err)
	}
	// 第二次推送：云端旧版本应进入 prev
	if err := c1.Upsert(sampleFiles()[1]); err != nil {
		t.Fatal(err)
	}
	if err := c1.Push(drive); err != nil {
		t.Fatal(err)
	}
	data, err := downloadAll(drive, cloudPrevDB)
	if err != nil {
		t.Fatalf("prev missing: %v", err)
	}
	if !validDBBytes(data) {
		t.Fatal("prev is not a valid db")
	}
}

func TestPullFallsBackToPrevOnCorrupt(t *testing.T) {
	drive := &fakeDrive{root: t.TempDir()}
	c, _ := newTestCatalog(t)
	if err := c.UpsertBatch(sampleFiles()); err != nil {
		t.Fatal(err)
	}
	if err := c.Push(drive); err != nil {
		t.Fatal(err)
	}
	// 再推一次，让云端第一版进入 prev（否则 prev 不存在）
	fourth := File{Path: "2024-06-30/d.jpg", Name: "d.jpg", Date: time.Now(), Size: 1}
	if err := c.Upsert(fourth); err != nil {
		t.Fatal(err)
	}
	if err := c.Push(drive); err != nil {
		t.Fatal(err)
	}
	// 模拟半截上传损坏了当前版本
	if err := os.WriteFile(drive.full(cloudPath(cloudDB)), []byte("garbage-not-sqlite"), 0o644); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(t.TempDir(), "catalog.db")
	if err := Pull(drive, other); err != nil {
		t.Fatalf("pull should recover from prev: %v", err)
	}
	c2, err := Open(other)
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	if n, _ := c2.Count(); n != 3 {
		t.Fatalf("recovered count=%d, want 3", n)
	}
}

func TestPullSkipsUnchangedCloud(t *testing.T) {
	drive := &fakeDrive{root: t.TempDir()}
	c, _ := newTestCatalog(t)
	if err := c.UpsertBatch(sampleFiles()); err != nil {
		t.Fatal(err)
	}
	if err := c.Push(drive); err != nil {
		t.Fatal(err)
	}
	other := filepath.Join(t.TempDir(), "catalog.db")
	if err := Pull(drive, other); err != nil {
		t.Fatal(err)
	}
	first, err := os.Stat(other)
	if err != nil {
		t.Fatal(err)
	}
	// 云端没变：不应重新下载（mtime/size 不变即跳过）
	if err := Pull(drive, other); err != nil {
		t.Fatal(err)
	}
	second, err := os.Stat(other)
	if err != nil {
		t.Fatal(err)
	}
	if !first.ModTime().Equal(second.ModTime()) {
		t.Fatal("pull re-downloaded unchanged cloud db")
	}
}

// 云端副本被误删/移动：本地库有数据行时 Pull 应标 dirty（pushLoop
// 随后重推恢复云端）——否则上次成功推送后 dirty 已清，云端副本永远
// 缺失、其他设备永远拉不到（死锁）。本地空库（全新安装）不标。
func TestPullSelfHealsMissingCloud(t *testing.T) {
	drive := &fakeDrive{root: t.TempDir()} // 云端完全没有 .pho

	// 本地有数据：清掉 dirty 标记，模拟"上次成功推送后已清"的状态
	c, local := newTestCatalog(t)
	if err := c.UpsertBatch(sampleFiles()); err != nil {
		t.Fatal(err)
	}
	c.Close()
	os.Remove(local + dirtySuffix)
	if err := Pull(drive, local); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(local + dirtySuffix); err != nil {
		t.Fatal("cloud copy missing but local has rows: Pull should mark dirty")
	}

	// 自愈闭环：重开读到 dirty → Push → 云端副本恢复
	c2, err := Open(local)
	if err != nil {
		t.Fatal(err)
	}
	defer c2.Close()
	if !c2.Dirty() {
		t.Fatal("Open should pick up the dirty sidecar")
	}
	if err := c2.Push(drive); err != nil {
		t.Fatal(err)
	}
	if ok, _ := drive.IsExist(cloudPath(cloudDB)); !ok {
		t.Fatal("cloud catalog.db not restored by self-heal push")
	}

	// 本地空库（全新安装、云端也没有）：不标 dirty，避免空库推上云端。
	// 注意必须用全新的空 drive——上面的自愈推送已把 drive 云端恢复了。
	c3, local3 := newTestCatalog(t)
	c3.Close()
	if err := Pull(&fakeDrive{root: t.TempDir()}, local3); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(local3 + dirtySuffix); err == nil {
		t.Fatal("empty local db should not trigger self-heal push")
	}
}

func validDBBytes(data []byte) bool {
	dir, err := os.MkdirTemp("", "catalogcheck")
	if err != nil {
		return false
	}
	defer os.RemoveAll(dir)
	p := filepath.Join(dir, "x.db")
	if err := os.WriteFile(p, data, 0o600); err != nil {
		return false
	}
	return validDB(p)
}
