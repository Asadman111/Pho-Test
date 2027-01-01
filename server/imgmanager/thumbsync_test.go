package imgmanager

import (
	"archive/zip"
	"bytes"
	"crypto/sha1"
	"encoding/hex"
	"os"
	"path/filepath"
	"sort"
	"testing"
)

func newThumbTestManager(t *testing.T) (*ImgManager, string) {
	t.Helper()
	dir := t.TempDir()
	im := NewImgManager(Option{WorkerNum: 1})
	t.Cleanup(func() { im.Close() })
	im.EnableCatalog(dir)
	id := "local|X:\\lib|"
	im.SetDriveID(id)
	sum := sha1.Sum([]byte(id))
	thumbDir := filepath.Join(dir, "thumbs", hex.EncodeToString(sum[:])[:16])
	return im, thumbDir
}

func writeThumb(t *testing.T, path, content string) {
	t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
}

// 导出→清空→导入往返：entry 为库内相对路径（无指纹前缀），内容一致。
func TestThumbZipRoundTrip(t *testing.T) {
	im, thumbDir := newThumbTestManager(t)
	writeThumb(t, filepath.Join(thumbDir, "2024", "a.jpg"), "AAA")
	writeThumb(t, filepath.Join(thumbDir, "2024", "sub", "b.jpg"), "BBBB")

	var buf bytes.Buffer
	n, err := im.ExportThumbZip(&buf)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("exported %d files, want 2", n)
	}

	zr, err := zip.NewReader(bytes.NewReader(buf.Bytes()), int64(buf.Len()))
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range zr.File {
		names = append(names, e.Name)
	}
	sort.Strings(names)
	want := []string{"2024/a.jpg", "2024/sub/b.jpg"}
	if len(names) != 2 || names[0] != want[0] || names[1] != want[1] {
		t.Fatalf("zip entries=%v, want %v", names, want)
	}

	// 清空后导入（模拟新设备拿到 zip）
	if err := os.RemoveAll(thumbDir); err != nil {
		t.Fatal(err)
	}
	m, err := im.ImportThumbZip(bytes.NewReader(buf.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	if m != 2 {
		t.Fatalf("imported %d files, want 2", m)
	}
	for rel, content := range map[string]string{"2024/a.jpg": "AAA", "2024/sub/b.jpg": "BBBB"} {
		got, err := os.ReadFile(filepath.Join(thumbDir, filepath.FromSlash(rel)))
		if err != nil {
			t.Fatalf("read %s: %v", rel, err)
		}
		if string(got) != content {
			t.Fatalf("%s content=%q, want %q", rel, got, content)
		}
	}
}

// 不可信 zip：.. 穿越条目跳过；前导斜杠按 readLocalThumb 口径剥离
// 当相对路径解包，正常条目照常解包。
func TestThumbZipImportRejectsTraversal(t *testing.T) {
	im, thumbDir := newThumbTestManager(t)

	var buf bytes.Buffer
	zw := zip.NewWriter(&buf)
	for _, name := range []string{"../evil.jpg", "/abs.jpg", "ok.jpg"} {
		fw, err := zw.Create(name)
		if err != nil {
			t.Fatal(err)
		}
		fw.Write([]byte("x"))
	}
	if err := zw.Close(); err != nil {
		t.Fatal(err)
	}

	n, err := im.ImportThumbZip(bytes.NewReader(buf.Bytes()))
	if err != nil {
		t.Fatal(err)
	}
	// /abs.jpg 按 readLocalThumb 口径剥掉前导斜杠当相对路径解包；
	// 只有 .. 穿越被跳过。
	if n != 2 {
		t.Fatalf("imported %d files, want 2 (only traversal skipped)", n)
	}
	for _, name := range []string{"ok.jpg", "abs.jpg"} {
		if _, err := os.Stat(filepath.Join(thumbDir, name)); err != nil {
			t.Fatalf("%s missing: %v", name, err)
		}
	}
	if _, err := os.Stat(filepath.Join(filepath.Dir(thumbDir), "evil.jpg")); err == nil {
		t.Fatal("traversal entry escaped thumb dir")
	}
}