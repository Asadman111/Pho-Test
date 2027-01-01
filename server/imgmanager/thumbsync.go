package imgmanager

import (
	"archive/zip"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
)

// ThumbCacheDir 返回本设备缩略图缓存目录（catDir/thumbs/<指纹16位>）。
// 未设置 drive 指纹时返回 false。缩略图跨设备迁移（zip 导出/导入）
// 与 GetThumbnail 本地命中都基于该目录。
func (im *ImgManager) ThumbCacheDir() (string, bool) {
	p := im.localThumbDir.Load()
	if p == nil {
		return "", false
	}
	return *p, true
}

// ExportThumbZip 把本设备缩略图缓存以 zip 流式写入 w，entry 为库内
// 相对路径（与 readLocalThumb 的路径口径一致，不含指纹目录前缀）。
// 返回写入的文件数。用于跨设备迁移：已导入设备导出、新设备导入，
// 避免新设备对全库缩略图逐张走网络在线生成。
func (im *ImgManager) ExportThumbZip(w io.Writer) (int, error) {
	dir, ok := im.ThumbCacheDir()
	if !ok {
		return 0, fmt.Errorf("thumb cache dir not set (drive id?)")
	}
	fi, err := os.Stat(dir)
	if err != nil || !fi.IsDir() {
		return 0, fmt.Errorf("thumb cache dir missing: %s", dir)
	}
	zw := zip.NewWriter(w)
	n := 0
	err = filepath.WalkDir(dir, func(p string, d os.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			return nil
		}
		rel, err := filepath.Rel(dir, p)
		if err != nil {
			return err
		}
		fw, err := zw.Create(filepath.ToSlash(rel))
		if err != nil {
			return err
		}
		f, err := os.Open(p)
		if err != nil {
			return err
		}
		defer f.Close()
		if _, err := io.Copy(fw, f); err != nil {
			return err
		}
		n++
		return nil
	})
	if err != nil {
		zw.Close()
		return n, err
	}
	return n, zw.Close()
}

// ImportThumbZip 把 zip（ExportThumbZip 产物或同构包）解包到本设备
// 缩略图缓存目录，覆盖同名文件。entry 视为不可信输入：绝对路径、
// ".." 穿越、符号链接一律跳过。先落临时文件再读中央目录（zip.Reader
// 需要 Seeker），返回写入的文件数。
func (im *ImgManager) ImportThumbZip(r io.Reader) (int, error) {
	dir, ok := im.ThumbCacheDir()
	if !ok {
		return 0, fmt.Errorf("thumb cache dir not set (drive id?)")
	}
	tmp, err := os.CreateTemp("", "pho-thumbs-import-*.zip")
	if err != nil {
		return 0, err
	}
	defer os.Remove(tmp.Name())
	if _, err := io.Copy(tmp, r); err != nil {
		tmp.Close()
		return 0, err
	}
	fi, err := tmp.Stat()
	if err != nil {
		tmp.Close()
		return 0, err
	}
	zr, err := zip.NewReader(tmp, fi.Size())
	if err != nil {
		tmp.Close()
		return 0, fmt.Errorf("invalid zip: %w", err)
	}
	sep := string(filepath.Separator)
	n := 0
	for _, e := range zr.File {
		if e.FileInfo().IsDir() || e.FileInfo().Mode()&os.ModeSymlink != 0 {
			continue
		}
		name := filepath.Clean(filepath.FromSlash(strings.TrimPrefix(e.Name, "/")))
		if filepath.IsAbs(name) || strings.HasPrefix(name, sep) ||
			name == ".." || strings.HasPrefix(name, ".."+sep) {
			continue // 穿越/绝对路径条目：跳过而非报错，容忍异构打包工具
		}
		full := filepath.Join(dir, name)
		if !strings.HasPrefix(full, dir+sep) {
			continue
		}
		rc, err := e.Open()
		if err != nil {
			return n, err
		}
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			rc.Close()
			return n, err
		}
		out, err := os.OpenFile(full, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, 0o644)
		if err != nil {
			rc.Close()
			return n, err
		}
		_, err = io.Copy(out, rc)
		out.Close()
		rc.Close()
		if err != nil {
			return n, err
		}
		n++
	}
	tmp.Close()
	return n, nil
}