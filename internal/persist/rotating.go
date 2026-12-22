package persist

import (
	"compress/gzip"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"time"

	"gstop/internal/logging"
	"gstop/internal/model"
)

// whitespace collapses runs of spaces in the version string into underscores.
var whitespace = regexp.MustCompile(`\s+`)

// rotatingWriter appends lines to a data-log file, rolling over by size: the full
// file is gzip-compressed and a new file (named from the current DBInfo and a
// fresh timestamp) is opened. Port of CompressedDynamicFileHandler.
type rotatingWriter struct {
	dbInfo      *model.DBInfo
	baseDir     string
	maxBytes    int64
	backupCount int
	logger      *logging.Logger

	file    *os.File
	name    string
	size    int64
	nowFunc func() time.Time
}

// newRotatingWriter creates the log directory and opens the first file.
func newRotatingWriter(dbInfo *model.DBInfo, baseDir string, maxBytes int64, backupCount int, logger *logging.Logger) *rotatingWriter {
	w := &rotatingWriter{
		dbInfo:      dbInfo,
		baseDir:     baseDir,
		maxBytes:    maxBytes,
		backupCount: backupCount,
		logger:      logger,
		nowFunc:     time.Now,
	}
	_ = os.MkdirAll(baseDir, 0o755)
	w.name = w.generateName()
	w.open()
	return w
}

func (w *rotatingWriter) open() {
	base := w.name
	for suffix := 0; ; suffix++ {
		candidate := base
		if suffix > 0 {
			ext := filepath.Ext(base)
			candidate = fmt.Sprintf("%s.%d%s", strings.TrimSuffix(base, ext), suffix, ext)
		}
		if _, err := os.Stat(candidate + ".gz"); err == nil {
			continue
		} else if !os.IsNotExist(err) {
			w.logger.Error("check data archive %q failed: %v", candidate, err)
			return
		}
		f, err := os.OpenFile(candidate, os.O_CREATE|os.O_EXCL|os.O_WRONLY, 0o600)
		if os.IsExist(err) {
			continue
		}
		if err != nil {
			w.logger.Error("open data log %q failed: %v", candidate, err)
			return
		}
		w.file, w.name, w.size = f, candidate, 0
		return
	}
}

// generateName builds gstoplog_GaussDB_<version>_<user>_<role>_<timestamp>.log,
// waiting up to ten seconds for the database version to be discovered.
func (w *rotatingWriter) generateName() string {
	version := "unknown"
	var snapshot model.DBInfoSnapshot
	for i := 0; i < 10; i++ {
		snapshot = w.dbInfo.Snapshot()
		version = whitespace.ReplaceAllString(snapshot.Version, "_")
		if version != "unknown" {
			break
		}
		time.Sleep(time.Second)
	}
	ts := w.nowFunc().Format("20060102_150405")
	name := "gstoplog_GaussDB_" + version + "_" + snapshot.User + "_" + snapshot.Role + "_" + ts + ".log"
	return filepath.Join(w.baseDir, name)
}

// write appends one line, rolling over first if it would exceed the size cap.
func (w *rotatingWriter) write(line string) {
	if w.file == nil {
		return
	}
	entry := line + "\n"
	if w.maxBytes > 0 && w.size+int64(len(entry)) > w.maxBytes {
		w.rollover()
	}
	if w.file == nil {
		return
	}
	if n, err := w.file.WriteString(entry); err == nil {
		w.size += int64(n)
	} else {
		w.logger.Error("write data log %q failed: %v", w.name, err)
	}
}

// rollover compresses the current file, prunes old backups, and opens a new file.
func (w *rotatingWriter) rollover() {
	if w.file != nil {
		if err := w.file.Close(); err != nil {
			w.logger.Error("close data log %q failed: %v", w.name, err)
			w.file = nil
			w.name = w.generateName()
			w.open()
			return
		}
		w.file = nil
	}
	if _, err := os.Stat(w.name); err == nil {
		if w.compress(w.name) {
			w.manageBackups()
		}
	}
	w.name = w.generateName()
	w.size = 0
	w.open()
}

// compress publishes only a completely written archive. Any read, write, close
// or publication failure leaves the source intact.
func (w *rotatingWriter) compress(filename string) bool {
	in, err := os.Open(filename)
	if err != nil {
		w.logger.Error("Compress log_file failed: %v", err)
		return false
	}
	defer in.Close()

	out, err := os.CreateTemp(filepath.Dir(filename), "."+filepath.Base(filename)+"-*.gz.tmp")
	if err != nil {
		w.logger.Error("Compress log_file failed: %v", err)
		return false
	}
	defer os.Remove(out.Name())
	defer out.Close()
	gz := gzip.NewWriter(out)
	if _, err := io.Copy(gz, in); err != nil {
		gz.Close()
		w.logger.Error("Compress log_file failed: %v", err)
		return false
	}
	if err := gz.Close(); err != nil {
		w.logger.Error("close compressed data failed: %v", err)
		return false
	}
	if err := out.Sync(); err != nil {
		w.logger.Error("sync compressed data failed: %v", err)
		return false
	}
	if err := out.Close(); err != nil {
		w.logger.Error("close compressed file failed: %v", err)
		return false
	}
	// Link publishes atomically without replacing an existing archive.
	if err := os.Link(out.Name(), filename+".gz"); err != nil {
		w.logger.Error("publish compressed data failed: %v", err)
		return false
	}
	if err := os.Remove(filename); err != nil {
		w.logger.Error("remove archived data log failed: %v", err)
		return false
	}
	return true
}

// manageBackups keeps at most backupCount compressed backups, deleting the oldest.
func (w *rotatingWriter) manageBackups() {
	entries, err := os.ReadDir(w.baseDir)
	if err != nil {
		w.logger.Error("Manage backup log failed: %v", err)
		return
	}
	type backup struct {
		path  string
		mtime time.Time
	}
	var backups []backup
	for _, e := range entries {
		if !strings.HasSuffix(e.Name(), ".gz") || !strings.Contains(e.Name(), "GaussDB") {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		backups = append(backups, backup{filepath.Join(w.baseDir, e.Name()), info.ModTime()})
	}
	sort.Slice(backups, func(i, j int) bool { return backups[i].mtime.Before(backups[j].mtime) })
	for len(backups) > w.backupCount {
		oldest := backups[0]
		os.Remove(oldest.path)
		w.logger.Info("Remove old log file: %s", filepath.Base(oldest.path))
		backups = backups[1:]
	}
}

// close closes the current file.
func (w *rotatingWriter) close() {
	if w.file != nil {
		w.file.Close()
		w.file = nil
	}
}
