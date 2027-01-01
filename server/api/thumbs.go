package api

import (
	"log"
	"net/http"
	"os"
)

// maxThumbImportBytes 限制缩略图导入上传上限（2 GiB；六千张缩略图
// 的 zip 通常几百 MB，留足余量）。
const maxThumbImportBytes = 2 << 30

// GET /thumbs/export — 本设备缩略图缓存以 zip 流式下发（跨设备迁移）。
// 指纹/缩略图目录未就绪返回 503；响应头先于 body 写出，流开始后的
// 错误只能截断（记日志）。
func (a *api) httpThumbsExport(w http.ResponseWriter, r *http.Request) {
	dir, ok := a.im.ThumbCacheDir()
	if !ok {
		w.WriteHeader(http.StatusServiceUnavailable)
		writeJSON(w, map[string]any{"error": "thumb cache not available (drive not set?)"})
		return
	}
	if fi, err := os.Stat(dir); err != nil || !fi.IsDir() {
		w.WriteHeader(http.StatusServiceUnavailable)
		writeJSON(w, map[string]any{"error": "thumb cache dir missing"})
		return
	}
	w.Header().Set("Content-Type", "application/zip")
	w.Header().Set("Content-Disposition", `attachment; filename="pho-thumbs.zip"`)
	if n, err := a.im.ExportThumbZip(w); err != nil {
		log.Printf("thumbs export stream error after %d files: %v", n, err)
	}
}

// POST /thumbs/import — 接收缩略图 zip，解包到本设备缩略图目录。
// 顺序关键：先把请求体流式落盘消费完（StageThumbZip），之后无论哪
// 一步失败，客户端都已发完、能收到干净的 JSON 错误。绝不能在不消费
// body 的情况下 return——Go 会丢弃未读 body 直接断连，客户端大文件
// 上传途中只会看到 Broken pipe（Android 端实测踩过）。
func (a *api) httpThumbsImport(w http.ResponseWriter, r *http.Request) {
	r.Body = http.MaxBytesReader(w, r.Body, maxThumbImportBytes)
	tmp, err := a.im.StageThumbZip(r.Body)
	if err != nil {
		w.WriteHeader(http.StatusInternalServerError)
		writeJSON(w, map[string]any{"imported": 0, "error": err.Error()})
		return
	}
	defer os.Remove(tmp)
	n, err := a.im.ExtractThumbZip(tmp)
	if err != nil {
		w.WriteHeader(http.StatusBadRequest)
		writeJSON(w, map[string]any{"imported": n, "error": err.Error()})
		return
	}
	writeJSON(w, map[string]any{"imported": n})
}