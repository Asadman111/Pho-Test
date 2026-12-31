package api

import (
	"encoding/json"
	"net/http"
)

// POST /import — 启动目录库导入扫描（异步）。
// 已在运行时返回 200 + started=false；drive/目录库未就绪返回 503。
func (a *api) httpImport(w http.ResponseWriter, r *http.Request) {
	already, err := a.im.StartImport()
	if err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		writeJSON(w, map[string]any{"started": false, "error": err.Error()})
		return
	}
	if already {
		w.WriteHeader(http.StatusOK)
	} else {
		w.WriteHeader(http.StatusAccepted)
	}
	writeJSON(w, map[string]any{"started": !already, "running": true})
}

// GET /import-status — 导入进度，供 UI 轮询。
func (a *api) httpImportStatus(w http.ResponseWriter, r *http.Request) {
	writeJSON(w, a.im.ImportStatus())
}

// GET /catalog-status — 目录库概况（条目数/待推送/已导入）。
func (a *api) httpCatalogStatus(w http.ResponseWriter, r *http.Request) {
	count, dirty, imported, err := a.im.CatalogStatus()
	if err != nil {
		w.WriteHeader(http.StatusServiceUnavailable)
		writeJSON(w, map[string]any{"error": err.Error()})
		return
	}
	writeJSON(w, map[string]any{"count": count, "dirty": dirty, "imported": imported})
}

func writeJSON(w http.ResponseWriter, v any) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(v)
}
