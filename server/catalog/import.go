package catalog

import (
	"io/fs"
	"mime"
	"path/filepath"
	"regexp"
	"strings"
	"sync"
	"time"
)

// Importer 递归扫描远端目录树，把文件位置写入目录库（导入/对账）。
//
// 日期推断优先级：文件名 > 目录名（由深到浅）> 文件 mtime。
// 不下载文件、不解析 EXIF——对几万张的库这是几十 GB 的流量，
// 不值得为日期精度付出。
//
// ponytail: 精度上限是"文件名/目录名里的日期"。相机原始文件名
// （IMG_0001.JPG 且目录无日期）只能落到 mtime。升级路径：对推断
// 失败的少数文件按需下载前 64KB 解析 EXIF。
type Importer struct {
	mu       sync.Mutex
	running  bool
	done     bool
	lastErr  string
	scanned  int64
	inserted int64
	failed   int64
}

// ImportStatus 是导入进度快照，供 HTTP 状态接口轮询。
type ImportStatus struct {
	Running  bool   `json:"running"`
	Done     bool   `json:"done"`
	Scanned  int64  `json:"scanned"`
	Inserted int64  `json:"inserted"`
	Failed   int64  `json:"failed"`
	LastErr  string `json:"lastErr,omitempty"`
}

// Start 异步开始一次导入扫描。已有扫描在跑时返回 true（不重复启动）。
// 重复运行是安全的：upsert 按 path 主键覆盖，可当对账用。
func (imp *Importer) Start(d Drive, c *Catalog) bool {
	imp.mu.Lock()
	if imp.running {
		imp.mu.Unlock()
		return true
	}
	imp.running = true
	imp.done = false
	imp.lastErr = ""
	imp.scanned, imp.inserted, imp.failed = 0, 0, 0
	imp.mu.Unlock()

	go func() {
		err := imp.run(d, c)
		imp.mu.Lock()
		imp.running = false
		if err != nil {
			imp.lastErr = err.Error()
		} else {
			imp.done = true
		}
		imp.mu.Unlock()
	}()
	return false
}

// Status 返回进度快照。
func (imp *Importer) Status() ImportStatus {
	imp.mu.Lock()
	defer imp.mu.Unlock()
	return ImportStatus{
		Running: imp.running, Done: imp.done,
		Scanned: imp.scanned, Inserted: imp.inserted,
		Failed: imp.failed, LastErr: imp.lastErr,
	}
}

func (imp *Importer) run(d Drive, c *Catalog) error {
	batch := make([]File, 0, 500)
	flush := func() {
		if len(batch) == 0 {
			return
		}
		n := int64(len(batch))
		err := c.UpsertBatch(batch)
		imp.mu.Lock()
		if err != nil {
			imp.failed += n
			imp.lastErr = err.Error()
		} else {
			imp.inserted += n
		}
		imp.mu.Unlock()
		batch = batch[:0]
	}
	scanErr := imp.walk(d, ".", &batch, flush)
	flush()
	if scanErr != nil {
		return scanErr
	}
	return c.MarkImported()
}

func (imp *Importer) walk(d Drive, dir string, batch *[]File, flush func()) error {
	return d.Range(dir, func(info fs.FileInfo) bool {
		name := info.Name()
		if info.IsDir() {
			// .thumbnail / .pho 是派生数据与目录库自身，不进库
			if name == defaultThumbnailDirName || name == cloudDir {
				return true
			}
			sub := filepath.Join(dir, name)
			// live_ 目录里只有视频是规范行（与 RangeByDate 语义一致），
			// 照片本体跳过，避免幽灵条目。
			liveDir := strings.HasPrefix(name, "live_")
			if err := imp.walkLiveAware(d, sub, liveDir, batch, flush); err != nil {
				imp.mu.Lock()
				imp.failed++
				imp.lastErr = err.Error()
				imp.mu.Unlock()
			}
			return true
		}
		imp.mu.Lock()
		imp.scanned++
		imp.mu.Unlock()
		p := filepath.Join(dir, name)
		*batch = append(*batch, File{
			Path:        p,
			Name:        name,
			Date:        InferDate(p, info.ModTime()),
			Size:        info.Size(),
			ContentType: mime.TypeByExtension(strings.TrimSuffix(filepath.Ext(name), ".aes")),
		})
		if len(*batch) >= 500 {
			flush()
		}
		return true
	})
}

// walkLiveAware 对 live_ 目录只收集视频，其他目录正常收集。
func (imp *Importer) walkLiveAware(d Drive, dir string, liveDir bool, batch *[]File, flush func()) error {
	if !liveDir {
		return imp.walk(d, dir, batch, flush)
	}
	return d.Range(dir, func(info fs.FileInfo) bool {
		if info.IsDir() {
			return true
		}
		if !isVideoName(info.Name()) {
			return true
		}
		imp.mu.Lock()
		imp.scanned++
		imp.mu.Unlock()
		p := filepath.Join(dir, info.Name())
		*batch = append(*batch, File{
			Path: p, Name: info.Name(),
			Date:        InferDate(p, info.ModTime()),
			Size:        info.Size(),
			ContentType: mime.TypeByExtension(filepath.Ext(info.Name())),
			IsLivePhoto: true,
		})
		if len(*batch) >= 500 {
			flush()
		}
		return true
	})
}

const defaultThumbnailDirName = ".thumbnail"

var (
	reDateFull = regexp.MustCompile(`^(\d{4})[-.]?(\d{2})[-.]?(\d{2})(?:[-_T]?(\d{2})(\d{2})(\d{2}))?`)
	reYearOnly = regexp.MustCompile(`^(\d{4})$`)
)

// InferDate 从相对路径推断拍摄日期：文件名（去扩展名）优先，
// 然后由深到浅扫目录段，全部落空用 modTime。
func InferDate(relPath string, modTime time.Time) time.Time {
	segments := strings.Split(filepath.ToSlash(relPath), "/")
	cands := make([]string, 0, len(segments)+1)
	base := segments[len(segments)-1]
	if i := strings.LastIndex(base, "."); i > 0 {
		base = base[:i]
	}
	cands = append(cands, base)
	for i := len(segments) - 2; i >= 0; i-- {
		cands = append(cands, segments[i])
	}
	for _, s := range cands {
		if t, ok := parseDay(s); ok {
			return t
		}
	}
	for _, s := range cands {
		if t, ok := parseYear(s); ok {
			return t
		}
	}
	return modTime
}

// parseDay 匹配 YYYYMMDD / YYYY-MM-DD / YYYY.MM.DD（可带时分秒）。
func parseDay(s string) (time.Time, bool) {
	m := reDateFull.FindStringSubmatch(s)
	if m == nil {
		return time.Time{}, false
	}
	y, mo, d := atoi(m[1]), atoi(m[2]), atoi(m[3])
	if mo < 1 || mo > 12 || d < 1 || d > 31 {
		return time.Time{}, false
	}
	hh, mm, ss := 0, 0, 0
	if m[4] != "" {
		hh, mm, ss = atoi(m[4]), atoi(m[5]), atoi(m[6])
		if hh > 23 || mm > 59 || ss > 59 {
			return time.Time{}, false
		}
	}
	return time.Date(y, time.Month(mo), d, hh, mm, ss, 0, time.Local), true
}

// parseYear 只认独立的 4 位年份段（如 2007/、2021/），落到当年 1 月 1 日。
func parseYear(s string) (time.Time, bool) {
	m := reYearOnly.FindStringSubmatch(s)
	if m == nil {
		return time.Time{}, false
	}
	y := atoi(m[1])
	if y < 1970 || y > 2100 {
		return time.Time{}, false
	}
	return time.Date(y, 1, 1, 0, 0, 0, 0, time.Local), true
}

func atoi(s string) int {
	n := 0
	for _, ch := range s {
		if ch < '0' || ch > '9' {
			return -1
		}
		n = n*10 + int(ch-'0')
	}
	return n
}

func isVideoName(name string) bool {
	switch strings.ToLower(filepath.Ext(name)) {
	case ".mp4", ".mov", ".avi", ".mkv", ".3gp", ".webm", ".m4v":
		return true
	}
	return false
}
