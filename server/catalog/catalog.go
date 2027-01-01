// Package catalog 维护远端存储中媒体文件的 SQLite 索引。
//
// 设计约定（v2）：DB 是主数据而非缓存——文件可以存放在远端任意位置，
// 位置信息只存在于本库中。因此推送采用"先备份云端当前版本为 prev，
// 再覆盖"的策略，且任何拉取都先做完整性校验，损坏时回退 prev。
//
// ponytail: 单写者假设（一部手机写自己的库）。多设备并发写会出现
// 后写覆盖先写；升级路径是引入 per-row updated_at 合并或设备分片。
package catalog

import (
	"bytes"
	"database/sql"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	_ "modernc.org/sqlite"
)

const (
	// 云端目录：与 .thumbnail 同级的隐藏目录
	cloudDir    = ".pho"
	cloudDB     = "catalog.db"
	cloudPrevDB = "catalog.prev.db"

	// dirty 标记放在 DB 文件之外的旁路文件里，而不是 meta 表：
	// 否则"上传后才清 dirty"会让云端副本永远带着 dirty=1，
	// 而"先清再传"又会在崩溃时丢掉待推送状态。
	dirtySuffix = ".dirty"
	syncSuffix  = ".sync"
)

// File 是 files 表的一行。Date 为拍摄时间（EXIF 优先，导入时逐级回退推断）。
type File struct {
	Path         string // 远端相对路径，任意目录结构
	Name         string
	Date         time.Time
	Size         int64
	ContentType  string
	IsLivePhoto  bool
	OriginID     string // 手机 asset id，同步查重用
	OriginDevice string
	Album        string // 虚拟相册名，空 = 不分组
	State        string // ok / missing
}

// Drive 是 catalog 需要的 StorageDrive 子集。
// 单独定义是为了避免 imgmanager <-> catalog 的导入环；
// imgmanager.StorageDrive 天然满足此接口。
type Drive interface {
	Upload(string, io.ReadCloser, int64, time.Time) error
	IsExist(string) (bool, error)
	Download(string) (io.ReadCloser, int64, error)
	// DownloadWithOffset 用于导入时只读文件头部解 EXIF（本地/Range 协议便宜）
	DownloadWithOffset(string, int64) (io.ReadCloser, int64, error)
	Range(string, func(fs.FileInfo) bool) error
}

type Catalog struct {
	mu    sync.Mutex // 串行化写事务与推送时的文件读取，防止把半截 DB 推上云
	db    *sql.DB
	local string
	dirty bool
}

const schema = `
CREATE TABLE IF NOT EXISTS files (
	path          TEXT PRIMARY KEY,
	name          TEXT NOT NULL DEFAULT '',
	date          INTEGER NOT NULL DEFAULT 0,
	size          INTEGER NOT NULL DEFAULT 0,
	content_type  TEXT NOT NULL DEFAULT '',
	is_live_photo INTEGER NOT NULL DEFAULT 0,
	origin_id     TEXT NOT NULL DEFAULT '',
	origin_device TEXT NOT NULL DEFAULT '',
	album         TEXT NOT NULL DEFAULT '',
	state         TEXT NOT NULL DEFAULT 'ok',
	updated_at    INTEGER NOT NULL DEFAULT 0
);
CREATE INDEX IF NOT EXISTS idx_files_date ON files(date);
CREATE INDEX IF NOT EXISTS idx_files_origin ON files(origin_id);
CREATE TABLE IF NOT EXISTS meta (key TEXT PRIMARY KEY, value TEXT NOT NULL DEFAULT '');
`

const metaImported = "imported"

// Open 打开（或创建）本地缓存 DB。dirty 状态由旁路标记文件持久化，
// 进程在 Push 前崩溃不会丢"尚未推送"这一事实（重启后重推，幂等）。
func Open(localPath string) (*Catalog, error) {
	db, err := sql.Open("sqlite", localPath)
	if err != nil {
		return nil, err
	}
	if _, err := db.Exec(schema); err != nil {
		db.Close()
		return nil, fmt.Errorf("catalog: init schema: %w", err)
	}
	c := &Catalog{db: db, local: localPath}
	if _, err := os.Stat(localPath + dirtySuffix); err == nil {
		c.dirty = true
	}
	return c, nil
}

func (c *Catalog) Close() error { return c.db.Close() }

// RemoveLocal 删除本地 DB 及其旁路文件（切换 drive 时旧缓存作废）。
// 调用前需确保没有打开的 Catalog 句柄。
func RemoveLocal(localPath string) {
	os.Remove(localPath)
	os.Remove(localPath + syncSuffix)
	os.Remove(localPath + dirtySuffix)
}

func (c *Catalog) Dirty() bool { c.mu.Lock(); defer c.mu.Unlock(); return c.dirty }

// markDirty 在写事务提交后调用（调用方已持有 c.mu）。
// 标记文件写失败不影响运行时正确性——内存 dirty 仍然权威。
func (c *Catalog) markDirty() {
	c.dirty = true
	os.WriteFile(c.local+dirtySuffix, []byte("1"), 0o600) //nolint:errcheck
}

func (c *Catalog) Upsert(f File) error { return c.UpsertBatch([]File{f}) }

// UpsertBatch 在一个事务里写入多行并标记 dirty，供导入/上传路径使用。
func (c *Catalog) UpsertBatch(files []File) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	tx, err := c.db.Begin()
	if err != nil {
		return err
	}
	defer tx.Rollback() //nolint:errcheck // 提交后为 no-op
	now := time.Now().Unix()
	for _, f := range files {
		if _, err := tx.Exec(`
INSERT INTO files(path,name,date,size,content_type,is_live_photo,origin_id,origin_device,album,state,updated_at)
VALUES(?,?,?,?,?,?,?,?,?, 'ok', ?)
ON CONFLICT(path) DO UPDATE SET
	name=excluded.name, date=excluded.date, size=excluded.size,
	content_type=excluded.content_type, is_live_photo=excluded.is_live_photo,
	origin_id=excluded.origin_id, origin_device=excluded.origin_device,
	album=excluded.album, state='ok', updated_at=excluded.updated_at`,
			f.Path, f.Name, f.Date.Unix(), f.Size, f.ContentType,
			b2i(f.IsLivePhoto), f.OriginID, f.OriginDevice, f.Album, now); err != nil {
			return fmt.Errorf("catalog: upsert %s: %w", f.Path, err)
		}
	}
	if err := tx.Commit(); err != nil {
		return err
	}
	c.markDirty()
	return nil
}

// Delete 移除一行并标记 dirty。
func (c *Catalog) Delete(p string) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, err := c.db.Exec(`DELETE FROM files WHERE path=?`, p); err != nil {
		return err
	}
	c.markDirty()
	return nil
}

// ListByDate 返回 date <= t 的文件，新在前，支持分页。
// 语义对齐 imgmanager.RangeByDate（按日期倒序遍历）。
func (c *Catalog) ListByDate(t time.Time, offset, maxReturn int) ([]File, error) {
	if t.IsZero() {
		t = time.Now()
	}
	rows, err := c.db.Query(`
SELECT path,name,date,size,content_type,is_live_photo,origin_id,origin_device,album,state
FROM files WHERE date<=? AND state='ok'
ORDER BY date DESC, path DESC LIMIT ? OFFSET ?`, t.Unix(), maxReturn, offset)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []File
	for rows.Next() {
		var (
			f          File
			date, size int64
			live, _    int
		)
		if err := rows.Scan(&f.Path, &f.Name, &date, &size, &f.ContentType, &live,
			&f.OriginID, &f.OriginDevice, &f.Album, &f.State); err != nil {
			return nil, err
		}
		f.Date = time.Unix(date, 0)
		f.Size = size
		f.IsLivePhoto = live == 1
		out = append(out, f)
	}
	return out, rows.Err()
}

// HasOrigin 判断某手机 asset 是否已在库中（同步查重，替代远端目录扫描）。
func (c *Catalog) HasOrigin(id string) (bool, error) {
	var n int
	err := c.db.QueryRow(`SELECT COUNT(*) FROM files WHERE origin_id=? AND origin_id<>''`, id).Scan(&n)
	return n > 0, err
}

func (c *Catalog) Count() (int, error) {
	var n int
	err := c.db.QueryRow(`SELECT COUNT(*) FROM files`).Scan(&n)
	return n, err
}

// MarkImported 标记"已完成一次全量导入扫描"。标志存在 DB 内
// （而非本地旁路文件），随 Pull/Push 跨设备生效。
// 调用方需持有 c.mu 的场景不适用——此方法自行加锁。
func (c *Catalog) MarkImported() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, err := c.db.Exec(`INSERT INTO meta(key,value) VALUES(?, '1')
ON CONFLICT(key) DO UPDATE SET value='1'`, metaImported); err != nil {
		return err
	}
	c.markDirty()
	return nil
}

// Imported 报告目录库是否已完成过全量导入。未导入时 RangeByDate
// 不会切到 DB 读路径——否则部分导入的库会把云端相册显示成空/残缺。
func (c *Catalog) Imported() (bool, error) {
	var v string
	err := c.db.QueryRow(`SELECT value FROM meta WHERE key=?`, metaImported).Scan(&v)
	if err == sql.ErrNoRows {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return v == "1", nil
}

// Push 将本地 DB 整文件推上云端。推送前先把云端当前版本备份为
// catalog.prev.db（备份失败则中止，保持 dirty），保证覆盖永不丢历史。
func (c *Catalog) Push(d Drive) error {
	if !c.Dirty() {
		return nil
	}
	if ok, err := d.IsExist(cloudPath(cloudDB)); err != nil {
		return err
	} else if ok {
		data, err := downloadAll(d, cloudDB)
		if err != nil {
			return fmt.Errorf("catalog: backup cloud db: %w", err)
		}
		if err := uploadBytes(d, cloudPrevDB, data); err != nil {
			return fmt.Errorf("catalog: push prev: %w", err)
		}
	}
	c.mu.Lock()
	data, err := os.ReadFile(c.local)
	c.mu.Unlock()
	if err != nil {
		return err
	}
	if err := uploadBytes(d, cloudDB, data); err != nil {
		return err
	}
	// 上传成功之后才清标记：崩溃在两者之间最多多推一次（幂等），不会漏推。
	// 云端副本本身不含任何 dirty 状态（标记在 DB 文件之外）。
	c.mu.Lock()
	c.dirty = false
	c.mu.Unlock()
	os.Remove(c.local + dirtySuffix) //nolint:errcheck
	return nil
}

// Pull 在 Open 之前调用：云端 DB 比本地 sidecar 记录的新才下载。
// 当前版本校验失败（半截上传/损坏）时自动回退 prev。
// 两边都无效时自愈：本地可用则标 dirty 等下次推送覆盖云端，
// 本地不可用则清空重建——任何情况下都不让调用方卡死在错误里。
func Pull(d Drive, localPath string) error {
	mtime, size, found, err := cloudDBStat(d)
	if err != nil {
		return err // 网络/协议错误：本次跳过，下次再试
	}
	if !found {
		// 云端副本缺失（被误删/移动）：本地库有效且已有数据行时标
		// dirty，强制重推恢复云端。否则上次成功推送后 dirty 已清，
		// 库副本永远不会再推、其他设备永远拉不到——死锁。
		// 本地无数据（全新安装）不标，避免空库推上云端。
		if catalogHasData(localPath) {
			os.WriteFile(localPath+dirtySuffix, []byte("1"), 0o600) //nolint:errcheck
		}
		return nil // 云端还没有 catalog.db 且本地无数据：正常，等待首次 Push
	}
	if mtimeStr, sizeStr, ok := readSidecar(localPath); ok && mtimeStr == fmt.Sprint(mtime.Unix()) && sizeStr == fmt.Sprint(size) {
		return nil // 云端没变
	}
	for _, name := range []string{cloudDB, cloudPrevDB} {
		data, err := downloadAll(d, name)
		if err != nil {
			continue
		}
		tmp := localPath + ".pull-tmp"
		if err := os.WriteFile(tmp, data, 0o600); err != nil {
			return err
		}
		if validDB(tmp) {
			os.Remove(localPath) //nolint:errcheck // Windows 下 rename 覆盖已存在文件
			if err := os.Rename(tmp, localPath); err != nil {
				os.Remove(tmp)
				return err
			}
			writeSidecar(localPath, mtime.Unix(), size)
			return nil
		}
		os.Remove(tmp) //nolint:errcheck
	}
	// 云端 current 与 prev 都无效：保留/重建本地，标 dirty 强制重推修复云端
	if !validDB(localPath) {
		os.Remove(localPath) //nolint:errcheck
	}
	os.WriteFile(localPath+dirtySuffix, []byte("1"), 0o600) //nolint:errcheck
	return nil
}

func cloudPath(name string) string { return filepath.Join(cloudDir, name) }

// cloudDBStat 先 IsExist 再 Range 拿云端 catalog.db 的 mtime/size。
// IsExist 前置是为了让"云端还没有 .pho 目录"在真实 drive 上
// （ReadDir 不存在的目录会报错）也被当作 not-found 而不是错误。
func cloudDBStat(d Drive) (mtime time.Time, size int64, found bool, err error) {
	ok, err := d.IsExist(cloudPath(cloudDB))
	if err != nil || !ok {
		return time.Time{}, 0, false, err
	}
	d.Range(cloudDir, func(info fs.FileInfo) bool {
		if info.Name() == cloudDB {
			mtime, size, found = info.ModTime(), info.Size(), true
			return false
		}
		return true
	})
	if !found {
		// IsExist 说有、Range 又没列出：以 Range 为准（可能是竞态）
		err = fmt.Errorf("catalog: %s exists but not listed", cloudPath(cloudDB))
	}
	return mtime, size, found, err
}

func downloadAll(d Drive, name string) ([]byte, error) {
	rc, _, err := d.Download(cloudPath(name))
	if err != nil {
		return nil, err
	}
	defer rc.Close()
	return io.ReadAll(rc)
}

func uploadBytes(d Drive, name string, data []byte) error {
	return d.Upload(cloudPath(name), io.NopCloser(bytes.NewReader(data)), int64(len(data)), time.Now())
}

// validDB 校验下载文件是本程序写出的、完好的 SQLite 库。
func validDB(p string) bool {
	db, err := sql.Open("sqlite", p)
	if err != nil {
		return false
	}
	defer db.Close()
	var n int
	if err := db.QueryRow(`SELECT COUNT(*) FROM sqlite_master WHERE name='files'`).Scan(&n); err != nil || n == 0 {
		return false
	}
	var res string
	if err := db.QueryRow(`PRAGMA integrity_check`).Scan(&res); err != nil || res != "ok" {
		return false
	}
	return true
}

// catalogHasData 报告 DB 文件是否存在且已有数据行（LIMIT 1，O(1)）。
// 先 Stat 挡住不存在的路径：sqlite 打开时会顺手创建空文件。
func catalogHasData(p string) bool {
	if _, err := os.Stat(p); err != nil {
		return false
	}
	db, err := sql.Open("sqlite", p)
	if err != nil {
		return false
	}
	defer db.Close()
	var one int
	if err := db.QueryRow(`SELECT 1 FROM files LIMIT 1`).Scan(&one); err != nil {
		return false // 无表（损坏/未初始化）或无行
	}
	return true
}

// sidecar 记录上次拉取时云端 catalog.db 的 (mtime, size)，判断云端是否有变化。
func readSidecar(localPath string) (mtime, size string, ok bool) {
	data, err := os.ReadFile(localPath + syncSuffix)
	if err != nil {
		return "", "", false
	}
	parts := strings.SplitN(string(data), " ", 2)
	if len(parts) != 2 {
		return "", "", false
	}
	return parts[0], parts[1], true
}

func writeSidecar(localPath string, mtime int64, size int64) {
	os.WriteFile(localPath+syncSuffix, []byte(fmt.Sprintf("%d %d", mtime, size)), 0o600) //nolint:errcheck
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}
