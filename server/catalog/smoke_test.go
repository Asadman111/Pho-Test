package catalog

import (
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/fregie/img_syncer/server/drive/local"
)

// TestSmokeImportRealLibrary 真实库冒烟：设环境变量 PHO_SMOKE_ROOT 指向
// 一个本地照片库（如 E:\100OLYMP）才运行，否则跳过（CI 安全）。
//
// PHO_SMOKE_THUMBS=0 可关闭缩略图生成只测索引速度。
//
//	go test ./server/catalog/ -run TestSmokeImportRealLibrary -v -timeout 20m
func TestSmokeImportRealLibrary(t *testing.T) {
	root := os.Getenv("PHO_SMOKE_ROOT")
	if root == "" {
		t.Skip("set PHO_SMOKE_ROOT to run real-library smoke test")
	}
	d, err := local.NewLocalDrive(root)
	if err != nil {
		t.Fatal(err)
	}
	tmp := t.TempDir()
	c, err := Open(filepath.Join(tmp, "catalog.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()

	thumbDir := ""
	if os.Getenv("PHO_SMOKE_THUMBS") != "0" {
		thumbDir = filepath.Join(tmp, "thumbs")
	}

	start := time.Now()
	imp := &Importer{}
	imp.Start(d, c, thumbDir)

	deadline := time.Now().Add(18 * time.Minute)
	var st ImportStatus
	for time.Now().Before(deadline) {
		st = imp.Status()
		if !st.Running {
			break
		}
		time.Sleep(time.Second)
	}
	elapsed := time.Since(start)

	if st.LastErr != "" {
		t.Fatalf("import error after %v: %s", elapsed, st.LastErr)
	}
	if !st.Done {
		t.Fatal("import did not finish within deadline")
	}
	t.Logf("DONE in %v: scanned=%d inserted=%d thumbs=%d failed=%d",
		elapsed.Round(time.Second), st.Scanned, st.Inserted, st.Thumbs, st.Failed)

	// 抽样打印最新 8 条（人工核对日期是否为拍摄时间而非导入时间）
	files, err := c.ListByDate(time.Time{}, 0, 8)
	if err != nil {
		t.Fatal(err)
	}
	for _, f := range files {
		t.Logf("  %s  %v  %dB", f.Path, f.Date.Format("2006-01-02 15:04:05"), f.Size)
	}
	n, _ := c.Count()
	t.Logf("total rows: %d", n)
}
