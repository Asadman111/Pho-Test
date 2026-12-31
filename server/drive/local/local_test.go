package local

import (
	"bytes"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func newTestDrive(t *testing.T) *Local {
	t.Helper()
	d, err := NewLocalDrive(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	return d
}

func TestUploadDownloadRoundTrip(t *testing.T) {
	d := newTestDrive(t)
	content := []byte("hello pho local drive")
	mtime := time.Date(2024, 7, 2, 10, 9, 40, 0, time.Local)

	if err := d.Upload("2024/07/02/a.jpg", io.NopCloser(bytes.NewReader(content)), int64(len(content)), mtime); err != nil {
		t.Fatal(err)
	}
	ok, err := d.IsExist("2024/07/02/a.jpg")
	if err != nil || !ok {
		t.Fatalf("IsExist=%v err=%v", ok, err)
	}
	rc, size, err := d.Download("2024/07/02/a.jpg")
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	got, err := io.ReadAll(rc)
	if err != nil {
		t.Fatal(err)
	}
	if !bytes.Equal(got, content) || size != int64(len(content)) {
		t.Fatalf("content=%q size=%d", got, size)
	}
	// mtime 保留
	fi, err := os.Stat(d.resolveOrFatal(t, "2024/07/02/a.jpg"))
	if err != nil {
		t.Fatal(err)
	}
	if !fi.ModTime().Equal(mtime.Truncate(time.Second)) {
		t.Errorf("mtime=%v want %v", fi.ModTime(), mtime)
	}
	// 无 upload-tmp 残留
	if _, err := os.Stat(d.resolveOrFatal(t, "2024/07/02/a.jpg.upload-tmp")); !os.IsNotExist(err) {
		t.Error("upload-tmp left behind")
	}
}

func TestRangeListsEntries(t *testing.T) {
	d := newTestDrive(t)
	for _, p := range []string{"2024/a.jpg", "2024/b.jpg", "2025/c.jpg", "top.txt"} {
		if err := d.Upload(p, io.NopCloser(bytes.NewReader([]byte("x"))), 1, time.Time{}); err != nil {
			t.Fatal(err)
		}
	}
	var names []string
	collect := func(dir string) {
		if err := d.Range(dir, func(info fs.FileInfo) bool {
			names = append(names, info.Name())
			return true
		}); err != nil {
			t.Fatal(err)
		}
	}
	collect(".")
	if len(names) != 3 {
		t.Fatalf("root entries=%v", names)
	}
	names = nil
	collect("2024")
	if len(names) != 2 {
		t.Fatalf("2024 entries=%v", names)
	}
	// deal 返回 false 应终止
	count := 0
	d.Range("2024", func(info fs.FileInfo) bool {
		count++
		return false
	})
	if count != 1 {
		t.Fatalf("early-break count=%d", count)
	}
}

func TestDownloadWithOffset(t *testing.T) {
	d := newTestDrive(t)
	content := []byte("0123456789")
	d.Upload("f.bin", io.NopCloser(bytes.NewReader(content)), int64(len(content)), time.Time{})
	rc, size, err := d.DownloadWithOffset("f.bin", 3)
	if err != nil {
		t.Fatal(err)
	}
	defer rc.Close()
	rest, _ := io.ReadAll(rc)
	if !bytes.Equal(rest, content[3:]) || size != int64(len(content)) {
		t.Fatalf("rest=%q size=%d", rest, size)
	}
}

func TestDeleteIdempotent(t *testing.T) {
	d := newTestDrive(t)
	d.Upload("gone.jpg", io.NopCloser(bytes.NewReader([]byte("x"))), 1, time.Time{})
	if err := d.Delete("gone.jpg"); err != nil {
		t.Fatal(err)
	}
	ok, _ := d.IsExist("gone.jpg")
	if ok {
		t.Fatal("file still exists after delete")
	}
	if err := d.Delete("gone.jpg"); err != nil {
		t.Fatalf("delete non-existent should be idempotent: %v", err)
	}
}

func TestTraversalRejected(t *testing.T) {
	d := newTestDrive(t)
	for _, bad := range []string{"../evil.jpg", "..\\evil.jpg", "../../windows/system32/x", "/etc/passwd", "C:/Windows/x"} {
		if _, err := d.resolve(bad); err == nil {
			t.Errorf("resolve(%q) should be rejected", bad)
		}
		if err := d.Upload(bad, io.NopCloser(bytes.NewReader([]byte("x"))), 1, time.Time{}); err == nil {
			t.Errorf("Upload(%q) should be rejected", bad)
		}
		if _, _, err := d.Download(bad); err == nil {
			t.Errorf("Download(%q) should be rejected", bad)
		}
	}
	// 正常路径不受影响
	if _, err := d.resolve("2024/07/a.jpg"); err != nil {
		t.Errorf("valid path rejected: %v", err)
	}
}

func TestNewLocalDriveValidation(t *testing.T) {
	if _, err := NewLocalDrive(""); err == nil {
		t.Error("empty root should fail")
	}
	if _, err := NewLocalDrive(filepath.Join(os.TempDir(), "definitely-not-exists-pho")); err == nil {
		t.Error("non-existent root should fail")
	}
	f := filepath.Join(t.TempDir(), "afile.txt")
	os.WriteFile(f, []byte("x"), 0o644) //nolint:errcheck
	if _, err := NewLocalDrive(f); err == nil {
		t.Error("file root should fail")
	}
}

func (d *Local) resolveOrFatal(t *testing.T, p string) string {
	t.Helper()
	full, err := d.resolve(p)
	if err != nil {
		t.Fatal(err)
	}
	return full
}
