package cli

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/nochinsky/baton/internal/adapter"
	"github.com/nochinsky/baton/internal/config"
	"github.com/nochinsky/baton/internal/run"
	"github.com/nochinsky/baton/internal/types"
)

func init() { fakeCLIs["stream"] = func() int { return fakeStream() } }

// fakeStream plays a worker CLI that prints a line, then waits for the signal file
// named by BATON_FAKE_SIGNAL to appear before printing its STATUS line and exiting,
// so a test can read the run's stdout log while the worker is still running. It
// gives up waiting after a minute, so a broken test never leaves it running.
func fakeStream() int {
	fmt.Println("stream line one")
	if signal := os.Getenv("BATON_FAKE_SIGNAL"); signal != "" {
		for i := 0; i < 1200; i++ {
			if _, err := os.Stat(signal); err == nil {
				break
			}
			time.Sleep(50 * time.Millisecond)
		}
	}
	fmt.Println("STATUS: done")
	return 0
}

// saveWatchRun saves a record and returns its run directory. A record with no status
// gets its lock held for the rest of the test, as a live baton holds it, so it reads as
// running rather than interrupted.
func saveWatchRun(t *testing.T, stateDir string, r *run.Record) string {
	t.Helper()
	if err := run.Save(r); err != nil {
		t.Fatal(err)
	}
	dir := filepath.Join(stateDir, "baton", "runs", r.ID)
	if r.Status == "" {
		f, err := os.Create(filepath.Join(dir, "lock"))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { f.Close() })
		if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// watchRowWith is the frame's line containing sub, or "" when no line does.
func watchRowWith(frame, sub string) string {
	lines := strings.Split(frame, "\n")
	for i, l := range lines {
		if strings.Contains(l, sub) {
			// a run's log or error line follows on its own indented line
			if i+1 < len(lines) && strings.HasPrefix(lines[i+1], "      ") {
				return l + "\n" + lines[i+1]
			}
			return l
		}
	}
	return ""
}

// watchTestTime is a fixed frame time, in local time so its HH:MM:SS is known.
var watchTestTime = time.Date(2025, 6, 15, 21, 14, 5, 0, time.Local)

func TestWatchRunningRows(t *testing.T) {
	at := watchTestTime
	live := func(id string, ago int64) *run.Record {
		return &run.Record{ID: id, Mode: types.ModeWrite, Worker: "mistral", Created: float64(at.Unix() - ago)}
	}

	t.Run("codex JSON event shows its text", func(t *testing.T) {
		state := setup(t)
		dir := saveWatchRun(t, state, live("1220-211002-add-tests", 134))
		writeFile(t, filepath.Join(dir, "stdout-1.log"),
			`{"type":"item.completed","item":{"id":"item_1","type":"agent_message","text":"Running go test ./internal/cli/..."}}`+"\n")
		frame := watchFrame(at)
		row := watchRowWith(frame, "1220-211002-add-tests")
		if !strings.Contains(row, "▸ Running go test ./internal/cli/...") {
			t.Errorf("row lacks the event's text:\n%s", frame)
		}
		if strings.Contains(row, `"item.completed"`) {
			t.Errorf("row shows the raw JSON line:\n%s", frame)
		}
		// id, mode, worker and the elapsed time (2m14s ago) are on the row
		for _, want := range []string{"write", "mistral", "2m14s"} {
			if !strings.Contains(row, want) {
				t.Errorf("row lacks %q:\n%s", want, frame)
			}
		}
	})

	t.Run("opencode JSON event shows its text, newlines flattened", func(t *testing.T) {
		state := setup(t)
		dir := saveWatchRun(t, state, live("1220-211340-probe", 12))
		writeFile(t, filepath.Join(dir, "stdout-1.log"),
			`{"type":"text","part":{"messageID":"msg_B","type":"text","text":"first line\nsecond line"}}`+"\n")
		frame := watchFrame(at)
		row := watchRowWith(frame, "1220-211340-probe")
		if !strings.Contains(row, "▸ first line second line") {
			t.Errorf("row lacks the event's text on one line:\n%s", frame)
		}
		if strings.Contains(row, `"part"`) {
			t.Errorf("row shows the raw JSON line:\n%s", frame)
		}
	})

	t.Run("top-level message field", func(t *testing.T) {
		state := setup(t)
		dir := saveWatchRun(t, state, live("1220-000020-msg", 12))
		writeFile(t, filepath.Join(dir, "stdout-1.log"), `{"type":"text","message":"hello there"}`+"\n")
		frame := watchFrame(at)
		if row := watchRowWith(frame, "1220-000020-msg"); !strings.Contains(row, "▸ hello there") {
			t.Errorf("row lacks the message field:\n%s", frame)
		}
	})

	t.Run("JSON event without a text field shows its type", func(t *testing.T) {
		state := setup(t)
		dir := saveWatchRun(t, state, live("1220-000021-raw", 12))
		writeFile(t, filepath.Join(dir, "stdout-1.log"),
			`{"type":"step_start","part":{"messageID":"msg_A","type":"step-start"}}`+"\n")
		frame := watchFrame(at)
		if row := watchRowWith(frame, "1220-000021-raw"); !strings.Contains(row, "▸ (step_start)") {
			t.Errorf("row lacks the event type:\n%s", frame)
		}
	})

	t.Run("a command or tool call shows as such", func(t *testing.T) {
		state := setup(t)
		dir := saveWatchRun(t, state, live("1220-000022-cmd", 12))
		writeFile(t, filepath.Join(dir, "stdout-1.log"),
			`{"type":"item.completed","item":{"type":"command_execution","command":"bash -lc 'go test ./...'","aggregated_output":"ok"}}`+"\n")
		dir2 := saveWatchRun(t, state, live("1220-000023-tool", 10))
		writeFile(t, filepath.Join(dir2, "stdout-1.log"),
			`{"type":"tool_use","part":{"tool":"read","state":{"status":"completed"}}}`+"\n")
		frame := watchFrame(at)
		if row := watchRowWith(frame, "1220-000022-cmd"); !strings.Contains(row, "▸ $ bash -lc 'go test ./...'") {
			t.Errorf("row lacks the command:\n%s", frame)
		}
		if row := watchRowWith(frame, "1220-000023-tool"); !strings.Contains(row, "▸ tool: read") {
			t.Errorf("row lacks the tool:\n%s", frame)
		}
	})

	t.Run("plain-text log shows its last non-empty line", func(t *testing.T) {
		state := setup(t)
		dir := saveWatchRun(t, state, live("1220-000022-plain", 12))
		writeFile(t, filepath.Join(dir, "stdout-1.log"), "line one\nline two\n\n")
		frame := watchFrame(at)
		row := watchRowWith(frame, "1220-000022-plain")
		if !strings.Contains(row, "▸ line two") {
			t.Errorf("row lacks the last line:\n%s", frame)
		}
		if strings.Contains(row, "line one") {
			t.Errorf("row shows an earlier line:\n%s", frame)
		}
	})

	t.Run("no log shows (no output yet)", func(t *testing.T) {
		state := setup(t)
		saveWatchRun(t, state, live("1220-000023-nolog", 12))
		frame := watchFrame(at)
		if row := watchRowWith(frame, "1220-000023-nolog"); !strings.Contains(row, "▸ (no output yet)") {
			t.Errorf("row lacks (no output yet):\n%s", frame)
		}
	})

	t.Run("empty log shows (no output yet)", func(t *testing.T) {
		state := setup(t)
		dir := saveWatchRun(t, state, live("1220-000024-empty", 12))
		writeFile(t, filepath.Join(dir, "stdout-1.log"), "\n\n")
		frame := watchFrame(at)
		if row := watchRowWith(frame, "1220-000024-empty"); !strings.Contains(row, "▸ (no output yet)") {
			t.Errorf("row lacks (no output yet):\n%s", frame)
		}
	})

	t.Run("newest log file wins", func(t *testing.T) {
		state := setup(t)
		dir := saveWatchRun(t, state, live("1220-000025-newest", 12))
		stdoutLog := filepath.Join(dir, "stdout-1.log")
		stderrLog := filepath.Join(dir, "stderr-1.log")
		writeFile(t, stdoutLog, "from stdout\n")
		writeFile(t, stderrLog, "from stderr\n")
		older := at.Add(-time.Hour)
		newer := at
		if err := os.Chtimes(stdoutLog, older, older); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(stderrLog, newer, newer); err != nil {
			t.Fatal(err)
		}
		frame := watchFrame(at)
		if row := watchRowWith(frame, "1220-000025-newest"); !strings.Contains(row, "from stderr") {
			t.Errorf("the more recently modified stderr log should win:\n%s", frame)
		}
		if err := os.Chtimes(stdoutLog, newer, newer); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(stderrLog, older, older); err != nil {
			t.Fatal(err)
		}
		frame = watchFrame(at)
		if row := watchRowWith(frame, "1220-000025-newest"); !strings.Contains(row, "from stdout") {
			t.Errorf("the more recently modified stdout log should win:\n%s", frame)
		}
	})

	t.Run("elapsed formats", func(t *testing.T) {
		state := setup(t)
		for _, c := range []struct {
			id   string
			ago  int64
			want string
		}{
			{"1220-000001-twelve", 12, "12s"},
			{"1220-000002-minutes", 134, "2m14s"},
			{"1220-000003-hours", 3720, "1h02m"},
		} {
			saveWatchRun(t, state, live(c.id, c.ago))
		}
		frame := watchFrame(at)
		if !strings.Contains(frame, "baton · 3 running · 21:14:05") {
			t.Errorf("frame lacks the header:\n%s", frame)
		}
		for _, c := range []struct {
			id   string
			want string
		}{
			{"1220-000001-twelve", "12s"},
			{"1220-000002-minutes", "2m14s"},
			{"1220-000003-hours", "1h02m"},
		} {
			if row := watchRowWith(frame, c.id); !strings.Contains(row, c.want) {
				t.Errorf("row of %s lacks %q:\n%s", c.id, c.want, frame)
			}
		}
	})

	t.Run("long lines are cut to 100 columns", func(t *testing.T) {
		state := setup(t)
		dir := saveWatchRun(t, state, live("1220-000004-long", 12))
		writeFile(t, filepath.Join(dir, "stdout-1.log"), strings.Repeat("x", 200)+"\n")
		saveWatchRun(t, state, &run.Record{
			ID: "1220-000005-longerr", Mode: types.ModeExplore, Worker: "local",
			Status: types.StatusFailed, Error: strings.Repeat("e", 200), Seconds: 4,
			Created: float64(at.Unix() - 100),
		})
		frame := watchFrame(at)
		for _, l := range strings.Split(frame, "\n") {
			if n := len([]rune(l)); n > watchWidth {
				t.Errorf("line is %d columns, over %d: %q", n, watchWidth, l)
			}
		}
		if row := watchRowWith(frame, "1220-000004-long"); !strings.Contains(row, "▸ "+strings.Repeat("x", 20)) {
			t.Errorf("the log line is cut but present:\n%s", frame)
		}
		if row := watchRowWith(frame, "1220-000005-longerr"); !strings.Contains(row, strings.Repeat("e", 10)) {
			t.Errorf("the error line is cut but present:\n%s", frame)
		}
	})
}

func TestWatchRecentRows(t *testing.T) {
	at := watchTestTime
	base := at.Unix()

	t.Run("a review shows its verdict", func(t *testing.T) {
		row := watchRecentRow(&run.Record{
			ID: "1220-000001-review-of-x", Mode: types.ModeReview, Worker: "vibe",
			Status: types.StatusUnknown, Verdict: types.VerdictShip, Seconds: 19,
			Created: float64(base),
		})
		if !strings.Contains(row, "  ship  ") || strings.Contains(row, "unknown") {
			t.Errorf("row: %q", row)
		}
	})

	t.Run("newest first, at most 5", func(t *testing.T) {
		state := setup(t)
		ids := make([]string, 7)
		for i := range ids {
			ids[i] = fmt.Sprintf("1220-0000%02d-rec-%d", i+1, i)
			// record 6 is the newest, record 0 the oldest
			saveWatchRun(t, state, &run.Record{
				ID: ids[i], Mode: types.ModeExplore, Worker: "mistral",
				Status: types.StatusDone, Seconds: 30,
				Created: float64(base - int64((7-i)*60)),
			})
		}
		frame := watchFrame(at)
		if strings.Contains(frame, "\nRUNNING\n") {
			t.Errorf("no run is live, yet the frame has a RUNNING section:\n%s", frame)
		}
		if !strings.Contains(frame, "\nRECENT\n") {
			t.Errorf("frame lacks the RECENT section:\n%s", frame)
		}
		prev := -1
		for i := 6; i >= 2; i-- {
			idx := strings.Index(frame, ids[i])
			if idx < 0 {
				t.Errorf("frame lacks %s:\n%s", ids[i], frame)
				continue
			}
			if idx < prev {
				t.Errorf("%s appears before a newer run:\n%s", ids[i], frame)
			}
			prev = idx
		}
		for _, id := range ids[:2] {
			if strings.Contains(frame, id) {
				t.Errorf("frame shows %s, older than the last 5:\n%s", id, frame)
			}
		}
	})

	t.Run("status text with a limit", func(t *testing.T) {
		state := setup(t)
		saveWatchRun(t, state, &run.Record{
			ID: "1220-000010-limited", Mode: types.ModeWrite, Worker: "mistral",
			Status: types.StatusDone, Limit: types.LimitTime, Seconds: 1082,
			Created: float64(base - 200),
		})
		frame := watchFrame(at)
		if row := watchRowWith(frame, "1220-000010-limited"); !strings.Contains(row, "done, hit the time limit") {
			t.Errorf("row lacks the status text with the limit:\n%s", frame)
		}
	})

	t.Run("failed run shows the first line of its error", func(t *testing.T) {
		state := setup(t)
		saveWatchRun(t, state, &run.Record{
			ID: "1220-000011-failed", Mode: types.ModeExplore, Worker: "local",
			Status: types.StatusFailed, Seconds: 4,
			Error:   "not logged in to Mistral\nrun `baton doctor` to see why\n",
			Created: float64(base - 100),
		})
		frame := watchFrame(at)
		row := watchRowWith(frame, "1220-000011-failed")
		// the error's first line, cut to fit the row like the frame's example shows
		if !strings.Contains(row, "failed") || !strings.Contains(row, "not logged in") {
			t.Errorf("row lacks the status or the error's first line:\n%s", frame)
		}
		if strings.Contains(frame, "baton doctor") {
			t.Errorf("frame shows a later line of the error:\n%s", frame)
		}
	})

	t.Run("seconds and finish time", func(t *testing.T) {
		state := setup(t)
		// created 100s before the frame, ran 1082s: finishes 982s after the frame time
		saveWatchRun(t, state, &run.Record{
			ID: "1220-000012-times", Mode: types.ModeWrite, Worker: "mistral",
			Status: types.StatusDone, Seconds: 1082,
			Created: float64(base - 100),
		})
		frame := watchFrame(at)
		row := watchRowWith(frame, "1220-000012-times")
		if !strings.Contains(row, "18m02s") {
			t.Errorf("row lacks the seconds as XmYYs:\n%s", frame)
		}
		if want := at.Add(982 * time.Second).Format("15:04"); !strings.Contains(row, want) {
			t.Errorf("row lacks the finish time %s (Created + Seconds):\n%s", want, frame)
		}
		if strings.Contains(row, at.Format("15:04")) {
			t.Errorf("row shows the frame time, not the finish time:\n%s", frame)
		}
	})
}

func TestWatchFrameEmpty(t *testing.T) {
	setup(t)
	frame := watchFrame(watchTestTime)
	for _, want := range []string{"baton · 0 running · 21:14:05", "nothing has run yet"} {
		if !strings.Contains(frame, want) {
			t.Errorf("frame lacks %q:\n%s", want, frame)
		}
	}
	if strings.Contains(frame, "RUNNING\n") || strings.Contains(frame, "RECENT\n") {
		t.Errorf("frame has a section although nothing has run:\n%s", frame)
	}
}

func TestWatchOnce(t *testing.T) {
	t.Run("no runs", func(t *testing.T) {
		setup(t)
		stdout, stderr, code := runMain(t, "watch", "--once")
		if code != 0 {
			t.Fatalf("code %d, stderr %s", code, stderr)
		}
		if !strings.Contains(stdout, "nothing has run yet") {
			t.Errorf("stdout:\n%s", stdout)
		}
		if strings.Contains(stdout, "\x1b") {
			t.Errorf("--once output has escape codes: %q", stdout)
		}
	})

	t.Run("live run", func(t *testing.T) {
		state := setup(t)
		id := "1220-211002-add-tests"
		dir := saveWatchRun(t, state, &run.Record{ID: id, Mode: types.ModeWrite, Worker: "mistral", Created: now()})
		writeFile(t, filepath.Join(dir, "stdout-1.log"), "Running go test ./internal/cli/...\n")
		stdout, stderr, code := runMain(t, "watch", "--once")
		if code != 0 {
			t.Fatalf("code %d, stderr %s", code, stderr)
		}
		for _, want := range []string{"baton · 1 running ·", "RUNNING", id, "write", "mistral", "▸ Running go test ./internal/cli/..."} {
			if !strings.Contains(stdout, want) {
				t.Errorf("stdout lacks %q:\n%s", want, stdout)
			}
		}
		if strings.Contains(stdout, "\x1b") {
			t.Errorf("--once output has escape codes: %q", stdout)
		}
	})

	t.Run("bad interval is a usage error", func(t *testing.T) {
		setup(t)
		if _, _, code := runMain(t, "watch", "--interval", "0"); code != 2 {
			t.Errorf("watch --interval 0: code %d, want 2", code)
		}
	})
}

func TestFormatSeconds(t *testing.T) {
	for _, c := range []struct {
		n    int
		want string
	}{
		{0, "0s"}, {12, "12s"}, {59, "59s"}, {60, "1m00s"}, {134, "2m14s"},
		{1082, "18m02s"}, {3599, "59m59s"}, {3600, "1h00m"}, {3720, "1h02m"}, {36000, "10h00m"},
	} {
		if got := formatSeconds(c.n); got != c.want {
			t.Errorf("formatSeconds(%d) = %q, want %q", c.n, got, c.want)
		}
	}
}

// TestStdoutLogStreamsWhileRunning is part 1: the attempt's stdout log is created
// before the worker starts and written as it runs, so while a worker that printed a
// line is still waiting, stdout-1.log already holds that line; when the worker
// exits the log is complete, exactly as when it was written after the exit.
func TestStdoutLogStreamsWhileRunning(t *testing.T) {
	setupDirect(t)
	ad, err := adapter.For("vibe")
	if err != nil {
		t.Fatal(err)
	}
	signal := filepath.Join(t.TempDir(), "continue")
	t.Setenv("BATON_FAKE_SIGNAL", signal)
	// release the worker even when the test fails, so it never lingers
	t.Cleanup(func() { os.WriteFile(signal, []byte("go\n"), 0o644) })
	worker := config.Worker{Name: "mistral", CLI: "vibe", Parallel: 1, Command: fakeCLICommand(t, "stream")}
	req := directRequest(t, worker, ad)
	done := make(chan error, 1)
	go func() { _, err := runWorker(req); done <- err }()
	runsDir, err := run.RunsDir()
	if err != nil {
		t.Fatal(err)
	}
	logPath := filepath.Join(runsDir, req.res.ID, "stdout-1.log")
	// while the worker still waits for the signal file, its first line is already
	// in the log
	deadline := time.Now().Add(30 * time.Second)
	for {
		data, _ := os.ReadFile(logPath)
		if strings.Contains(string(data), "stream line one") {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("stdout-1.log never held the worker's line while it ran; last content: %q", data)
		}
		time.Sleep(50 * time.Millisecond)
	}
	select {
	case err := <-done:
		t.Fatalf("the worker exited before the signal file existed: %v", err)
	default:
	}
	// release the worker; the log is then complete, exactly as before
	if err := os.WriteFile(signal, []byte("go\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(30 * time.Second):
		t.Fatal("the worker never finished after the signal file appeared")
	}
	data, err := os.ReadFile(logPath)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "stream line one") || !strings.Contains(string(data), "STATUS: done") {
		t.Errorf("stdout-1.log is not the worker's complete stdout:\n%s", data)
	}
	if req.res.Status != types.StatusDone {
		t.Errorf("status: %q", req.res.Status)
	}
}
