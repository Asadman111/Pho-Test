// Package local 提供基于本地文件系统的 StorageDrive 实现。
// 桌面端主形态：把本地文件夹直接设为存储根，无需网络协议。
//
// 路径安全：所有入口经 resolve() 防穿越（gRPC/HTTP 来的路径视为不可信输入）。
package local

import (
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"time"
)

type Local struct {
	root string // 绝对路径（cleaned）
}

func NewLocalDrive(root string) (*Local, error) {
	if root == "" {
		return nil, fmt.Errorf("root path is empty")
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	fi, err := os.Stat(abs)
	if err != nil {
		return nil, fmt.Errorf("local root %s not accessible: %w", abs, err)
	}
	if !fi.IsDir() {
		return nil, fmt.Errorf("local root %s is not a dir", abs)
	}
	return &Local{root: abs}, nil
}

func (d *Local) RootPath() string    { return d.root }
func (d *Local) IsRootPathSet() bool { return d.root != "" }

// SetRootPath 重新校验并更换根目录（与云盘 drive 的语义一致）。
func (d *Local) SetRootPath(root string) error {
	nd, err := NewLocalDrive(root)
	if err != nil {
		return err
	}
	d.root = nd.root
	return nil
}

func (d *Local) Close() error { return nil }

// resolve 把 drive 相对路径（斜杠或反斜杠均可）解析为 root 内的绝对路径，
// 拒绝绝对路径、前导分隔符（Windows 上 IsAbs 不认 "\xxx"）与 .. 穿越。
func (d *Local) resolve(p string) (string, error) {
	cleaned := filepath.Clean(filepath.FromSlash(p))
	sep := string(filepath.Separator)
	if filepath.IsAbs(cleaned) || strings.HasPrefix(cleaned, sep) ||
		cleaned == ".." || strings.HasPrefix(cleaned, ".."+sep) {
		return "", fmt.Errorf("invalid path: %s", p)
	}
	full := filepath.Join(d.root, cleaned)
	if full != d.root && !strings.HasPrefix(full, d.root+string(filepath.Separator)) {
		return "", fmt.Errorf("path escapes root: %s", p)
	}
	return full, nil
}

func (d *Local) IsExist(p string) (bool, error) {
	full, err := d.resolve(p)
	if err != nil {
		return false, err
	}
	_, err = os.Stat(full)
	if os.IsNotExist(err) {
		return false, nil
	}
	return err == nil, err
}

// Upload 整文件写入：临时文件 + rename，崩溃不会留半截文件
// （与云端链路 sizeCheckReader 的截断防护同一安全取向）。
func (d *Local) Upload(p string, r io.ReadCloser, _ int64, lastModified time.Time) error {
	defer r.Close()
	full, err := d.resolve(p)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
		return err
	}
	tmp := full + ".upload-tmp"
	f, err := os.Create(tmp)
	if err != nil {
		return err
	}
	if _, err := io.Copy(f, r); err != nil {
		f.Close()
		os.Remove(tmp) //nolint:errcheck
		return err
	}
	if err := f.Close(); err != nil {
		os.Remove(tmp) //nolint:errcheck
		return err
	}
	if err := os.Rename(tmp, full); err != nil {
		os.Remove(tmp) //nolint:errcheck
		return err
	}
	if !lastModified.IsZero() {
		// mtime 保留失败不致命（部分文件系统精度低）
		_ = os.Chtimes(full, lastModified, lastModified)
	}
	return nil
}

func (d *Local) Download(p string) (io.ReadCloser, int64, error) {
	full, err := d.resolve(p)
	if err != nil {
		return nil, 0, err
	}
	fi, err := os.Stat(full)
	if err != nil {
		return nil, 0, err
	}
	f, err := os.Open(full)
	if err != nil {
		return nil, 0, err
	}
	return f, fi.Size(), nil
}

func (d *Local) DownloadWithOffset(p string, offset int64) (io.ReadCloser, int64, error) {
	full, err := d.resolve(p)
	if err != nil {
		return nil, 0, err
	}
	f, err := os.Open(full)
	if err != nil {
		return nil, 0, err
	}
	if _, err := f.Seek(offset, io.SeekStart); err != nil {
		f.Close()
		return nil, 0, err
	}
	fi, err := f.Stat()
	if err != nil {
		f.Close()
		return nil, 0, err
	}
	// 与 webdav 一致：返回文件总大小（非剩余大小）
	return f, fi.Size(), nil
}

// Delete 幂等：文件不存在视为成功（与 DeleteSingleImg 的容错一致）。
func (d *Local) Delete(p string) error {
	full, err := d.resolve(p)
	if err != nil {
		return err
	}
	if err := os.Remove(full); err != nil && !os.IsNotExist(err) {
		return err
	}
	return nil
}

func (d *Local) Range(dir string, deal func(fs.FileInfo) bool) error {
	full, err := d.resolve(dir)
	if err != nil {
		return err
	}
	entries, err := os.ReadDir(full)
	if err != nil {
		return err
	}
	for _, e := range entries {
		info, err := e.Info()
		if err != nil {
			continue // 扫描期间消失的文件，跳过（与 RangeByDate 的容错一致）
		}
		if !deal(info) {
			break
		}
	}
	return nil
}
