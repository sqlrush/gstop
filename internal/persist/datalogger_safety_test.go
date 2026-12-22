package persist

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"gstop/internal/config"
	"gstop/internal/logging"
	"gstop/internal/monitor"
)

type sampleLogSource struct {
	items, values []string
	state         monitor.RefreshState
}

func (s *sampleLogSource) LogFields() ([]string, []string, []int) {
	widths := make([]int, len(s.items))
	return s.items, s.values, widths
}
func (s *sampleLogSource) RefreshState() monitor.RefreshState { return s.state }

func TestFailedOrExpiredSamplesAreNotLoggedAsCurrentValues(t *testing.T) {
	now := time.Now()
	cases := []struct {
		name  string
		state monitor.RefreshState
		want  string
	}{
		{"fresh", monitor.RefreshState{Phase: monitor.RefreshFresh, LastSuccess: now}, "731"},
		{"failed", monitor.RefreshState{Phase: monitor.RefreshError, LastSuccess: now}, "--"},
		{"timeout", monitor.RefreshState{Phase: monitor.RefreshTimeout, LastSuccess: now}, "--"},
		{"not-collected", monitor.RefreshState{Phase: monitor.RefreshLoading}, "--"},
		{"stuck", monitor.RefreshState{Phase: monitor.RefreshRefreshing, LastSuccess: now.Add(-time.Minute)}, "--"},
		{"refreshing-recent", monitor.RefreshState{Phase: monitor.RefreshRefreshing, LastSuccess: now}, "731"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			path := filepath.Join(t.TempDir(), "sample.log")
			f, err := os.Create(path)
			if err != nil {
				t.Fatal(err)
			}
			source := &sampleLogSource{items: []string{"TPS"}, values: []string{"731"}, state: tc.state}
			empty := &sampleLogSource{}
			d := &DataLogger{osSrc: empty, dbSrc: empty, insSrc: source,
				cfg:    config.FromMap(map[string]any{"main": map[string]any{"daemon": true, "interval": 1}}),
				writer: &rotatingWriter{file: f, logger: logging.New("test", "")}}
			d.writeRow()
			d.writer.close()
			data, err := os.ReadFile(path)
			if err != nil {
				t.Fatal(err)
			}
			lines := strings.Split(strings.TrimSpace(string(data)), "\n")
			if len(lines) != 2 || !strings.HasSuffix(lines[1], " - "+tc.want) {
				t.Fatalf("unexpected data row: %q, want value %q", data, tc.want)
			}
			if source.values[0] != "731" {
				t.Fatal("logging mutated the cached measurement")
			}
		})
	}
}
