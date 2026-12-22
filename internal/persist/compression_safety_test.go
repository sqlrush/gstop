package persist

import (
	"compress/gzip"
	"io"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gstop/internal/logging"
	"gstop/internal/model"
)

func TestCompressionReadFailurePreservesSourceAndPublishesNoArchive(t *testing.T) {
	source := filepath.Join(t.TempDir(), "unreadable.log")
	if err := os.Mkdir(source, 0o700); err != nil {
		t.Fatal(err)
	}
	w := &rotatingWriter{logger: logging.New("test", "")}
	w.compress(source) // Opening a directory succeeds; copying its bytes fails.
	if _, err := os.Stat(source); err != nil {
		t.Fatalf("source lost after read failure: %v", err)
	}
	if _, err := os.Stat(source + ".gz"); !os.IsNotExist(err) {
		t.Fatalf("incomplete archive was published: %v", err)
	}
}

func TestSameSecondRotationsPreserveEveryDataRow(t *testing.T) {
	info := model.NewDBInfo()
	info.SetSnapshot(model.DBInfoSnapshot{Version: "test", User: "tester", Role: "primary"})
	dir := t.TempDir()
	w := &rotatingWriter{dbInfo: info, baseDir: dir, maxBytes: 8, backupCount: 10,
		logger: logging.New("test", ""), nowFunc: func() time.Time { return time.Unix(1, 0) }}
	w.name = w.generateName()
	w.open()
	for _, value := range []string{"first", "second", "third"} {
		w.write(value)
	}
	w.close()
	var rows []string
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, entry := range entries {
		f, err := os.Open(filepath.Join(dir, entry.Name()))
		if err != nil {
			t.Fatal(err)
		}
		var reader io.Reader = f
		var gz *gzip.Reader
		if strings.HasSuffix(entry.Name(), ".gz") {
			gz, err = gzip.NewReader(f)
			if err != nil {
				t.Fatal(err)
			}
			reader = gz
		}
		data, err := io.ReadAll(reader)
		if gz != nil {
			gz.Close()
		}
		f.Close()
		if err != nil {
			t.Fatal(err)
		}
		rows = append(rows, strings.TrimSpace(string(data)))
	}
	for _, want := range []string{"first", "second", "third"} {
		count := 0
		for _, row := range rows {
			if row == want {
				count++
			}
		}
		if count != 1 {
			t.Fatalf("row %q found %d times in %q", want, count, rows)
		}
	}
}
