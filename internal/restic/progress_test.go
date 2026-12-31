package restic

import (
	"bytes"
	"strings"
	"testing"
	"time"
)

func TestDecodeBackupStatus(t *testing.T) {
	line := `{"message_type":"status","seconds_elapsed":12,"seconds_remaining":48,"percent_done":0.25,"total_files":1200,"files_done":300,"total_bytes":2048,"bytes_done":512,"current_files":["a.bin","b.bin"],"error_count":0}`

	ev, err := decode([]byte(line), KindBackup)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	s, ok := ev.(Status)
	if !ok {
		t.Fatalf("got %T, want Status", ev)
	}
	if s.FilesDone != 300 || s.BytesDone != 512 {
		t.Errorf("progress = %d files / %d bytes, want 300/512", s.FilesDone, s.BytesDone)
	}
	if s.Elapsed != 12*time.Second || s.Remaining != 48*time.Second {
		t.Errorf("durations = %v / %v, want 12s/48s", s.Elapsed, s.Remaining)
	}
	if len(s.Current) != 2 {
		t.Errorf("current files = %d, want 2", len(s.Current))
	}
}

// Restore reports progress under files_restored/bytes_restored rather than
// files_done/bytes_done. Getting this wrong yields a progress bar pinned at
// zero for the whole restore, which is exactly when the user is most anxious.
func TestDecodeRestoreStatusUsesRestoredFields(t *testing.T) {
	line := `{"message_type":"status","seconds_elapsed":5,"percent_done":0.5,"total_files":10,"files_restored":4,"total_bytes":1000,"bytes_restored":500}`

	ev, err := decode([]byte(line), KindRestore)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	s := ev.(Status)
	if s.FilesDone != 4 || s.BytesDone != 500 {
		t.Errorf("progress = %d/%d, want 4/500", s.FilesDone, s.BytesDone)
	}
	if !s.Writing {
		t.Error("with 500 bytes written, it is not said to write")
	}

	// What it finds as it should be is not written again, and restic counts that apart. Reading
	// back what was restored is nothing else.
	line2 := `{"message_type":"status","percent_done":0,"total_files":15,"files_restored":5,"files_skipped":3,"bytes_skipped":188743680}`
	ev, _ = decode([]byte(line2), KindRestore)
	if s := ev.(Status); s.FilesDone != 8 || s.Files != 18 || s.BytesDone != 188743680 || s.Bytes != 188743680 || s.Writing {
		t.Errorf("reading back: %d of %d files, %d of %d bytes, and writing is %v", s.FilesDone, s.Files, s.BytesDone, s.Bytes, s.Writing)
	}

	// Of one film out of a folder it says that it has done five things, with four folders on
	// the way down to it.
	line3 := `{"message_type":"status","percent_done":1,"total_files":1,"files_restored":5,"total_bytes":1000,"bytes_restored":1000}`
	ev, _ = decode([]byte(line3), KindRestore)
	if s := ev.(Status); s.FilesDone != 1 || s.Files != 1 {
		t.Errorf("%d of %d files are done", s.FilesDone, s.Files)
	}

	// The same line read as a backup must NOT pick those fields up.
	ev2, _ := decode([]byte(line), KindBackup)
	if s2 := ev2.(Status); s2.BytesDone != 0 {
		t.Errorf("backup kind read restore fields: got %d, want 0", s2.BytesDone)
	}
}

func TestDecodeBackupSummary(t *testing.T) {
	line := `{"message_type":"summary","files_new":10,"files_changed":2,"files_unmodified":88,"data_added":4096,"data_added_packed":2048,"total_files_processed":100,"total_bytes_processed":10240,"total_duration":63.5,"snapshot_id":"abc123"}`

	ev, err := decode([]byte(line), KindBackup)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	s, ok := ev.(BackupSummary)
	if !ok {
		t.Fatalf("got %T, want BackupSummary", ev)
	}
	if s.SnapshotID != "abc123" {
		t.Errorf("snapshot = %q, want abc123", s.SnapshotID)
	}
	if s.FilesUnmodified != 88 || s.DataAddedPack != 2048 {
		t.Errorf("unmodified=%d packed=%d, want 88/2048", s.FilesUnmodified, s.DataAddedPack)
	}
	if s.Duration != 63500*time.Millisecond {
		t.Errorf("duration = %v, want 63.5s", s.Duration)
	}
}

func TestDecodeError(t *testing.T) {
	line := `{"message_type":"error","error":{"message":"permission denied"},"during":"archival","item":"C:\\locked.bin"}`

	ev, err := decode([]byte(line), KindBackup)
	if err != nil {
		t.Fatalf("decode: %v", err)
	}
	e := ev.(ErrorEvent)
	if e.Message != "permission denied" || e.During != "archival" {
		t.Errorf("got %+v", e)
	}
}

// A check puts all it has to say in the same form: what it found damaged, that
// storage had to be asked twice, and what ssh and rclone say. As restic 0.20.0 wrote
// them on 2026-12-26.
func TestWhatACheckSaysOnTheWay(t *testing.T) {
	var said []string
	var text bytes.Buffer
	scanStderr(strings.NewReader(`{"message_type":"error","message":"subprocess ssh: Welcome to nas. Whoever signs in here is written down."}
{"message_type":"error","message":"rclone: 2026/12/26 23:21:04 NOTICE: Config file \"/home/.config/rclone/rclone.conf\" not found - using defaults"}
{"message_type":"error","message":"List(data) returned error, retrying after 1.035178326s: unexpected HTTP response (502): 502 Bad Gateway"}
{"message_type":"error","message":"List(data) operation successful after 1 retries"}
{"message_type":"error","message":"pack 6094ff2a: does not exist\n"}
{"message_type":"exit_error","code":1,"message":"Fatal: repository contains errors"}
`), &text, func(ev Event) { said = append(said, ev.(ErrorEvent).Message) })
	if len(said) != 1 || said[0] != "pack 6094ff2a: does not exist" {
		t.Errorf("found wrong: %q", said)
	}
	if got := text.String(); !strings.Contains(got, "\nList(data) operation successful after 1 retries\n") || !strings.Contains(got, "contains errors") {
		t.Errorf("kept for the failure: %q", got)
	}
}

// A message type we do not model must be surfaced, never fatal: restic adds
// message types between releases and an upgrade must not break backups.
func TestUnknownMessageTypeIsNotAnError(t *testing.T) {
	ev, err := decode([]byte(`{"message_type":"verbose_status","action":"new"}`), KindBackup)
	if err != nil {
		t.Fatalf("unknown type returned an error: %v", err)
	}
	u, ok := ev.(Unknown)
	if !ok {
		t.Fatalf("got %T, want Unknown", ev)
	}
	if u.Type != "verbose_status" {
		t.Errorf("type = %q", u.Type)
	}
}

// One corrupt line must not abandon a backup that has already uploaded most of
// its data.
func TestScanSurvivesMalformedLine(t *testing.T) {
	in := strings.Join([]string{
		`{"message_type":"status","bytes_done":1}`,
		`{"message_type":"status", TRUNCATED`,
		``,
		`{"message_type":"summary","snapshot_id":"zz"}`,
	}, "\n")

	var statuses, unknowns, summaries int
	err := scanJSON(strings.NewReader(in), KindBackup, func(ev Event) {
		switch ev.(type) {
		case Status:
			statuses++
		case Unknown:
			unknowns++
		case BackupSummary:
			summaries++
		}
	})
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	if statuses != 1 || unknowns != 1 || summaries != 1 {
		t.Errorf("status=%d unknown=%d summary=%d, want 1/1/1", statuses, unknowns, summaries)
	}
}

// current_files can push a status line past bufio.Scanner's 64 KiB default,
// which would truncate it mid-JSON and lose the message.
func TestScanHandlesLinesOver64KiB(t *testing.T) {
	var b strings.Builder
	b.WriteString(`{"message_type":"status","bytes_done":7,"current_files":[`)
	for i := 0; i < 3000; i++ {
		if i > 0 {
			b.WriteString(",")
		}
		b.WriteString(`"C:\\some\\reasonably\\long\\path\\to\\a\\workshop\\file\\`)
		b.WriteString(strings.Repeat("x", 20))
		b.WriteString(`.bin"`)
	}
	b.WriteString(`]}`)
	if b.Len() < 64*1024 {
		t.Fatalf("test line only %d bytes; not exercising the limit", b.Len())
	}

	var got int64
	err := scanJSON(strings.NewReader(b.String()), KindBackup, func(ev Event) {
		if s, ok := ev.(Status); ok {
			got = s.BytesDone
		}
	})
	if err != nil {
		t.Fatalf("scan: %v", err)
	}
	if got != 7 {
		t.Errorf("bytes_done = %d, want 7 (line was likely truncated)", got)
	}
}
