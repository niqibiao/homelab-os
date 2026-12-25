package main

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"mime/multipart"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// throttledReader emits chunks with a fixed pause between writes so a request
// body takes longer than the server's global ReadTimeout while making steady progress.
type throttledReader struct {
	data      []byte
	offset    int
	chunkSize int
	delay     time.Duration
}

func (tr *throttledReader) Read(p []byte) (int, error) {
	if tr.offset >= len(tr.data) {
		return 0, io.EOF
	}
	if tr.offset > 0 && tr.delay > 0 {
		time.Sleep(tr.delay)
	}
	n := tr.chunkSize
	if n <= 0 || n > len(p) {
		n = len(p)
	}
	rem := len(tr.data) - tr.offset
	if n > rem {
		n = rem
	}
	copy(p[:n], tr.data[tr.offset:tr.offset+n])
	tr.offset += n
	return n, nil
}

// stallingReader emits an initial prefix and then blocks until released, simulating
// a dead/stalled upload or normal POST body.
type stallingReader struct {
	prefix  []byte
	sent    bool
	release <-chan struct{}
}

func (sr *stallingReader) Read(p []byte) (int, error) {
	if !sr.sent && len(sr.prefix) > 0 {
		n := copy(p, sr.prefix)
		sr.prefix = sr.prefix[n:]
		if len(sr.prefix) == 0 {
			sr.sent = true
		}
		return n, nil
	}
	<-sr.release
	return 0, io.EOF
}

func TestSlowUploadSurvivesReadTimeoutAndStalledPostFails(t *testing.T) {
	site := installTestSite(t)
	site.EnableSharedStorage = true
	origRoots, origRename, origIdle := allowedDriveRoots, fileRenameNoReplace, uploadReadIdleTimeout
	t.Cleanup(func() {
		allowedDriveRoots = origRoots
		fileRenameNoReplace = origRename
		uploadReadIdleTimeout = origIdle
	})

	driveDir := t.TempDir()
	allowedDriveRoots = []driveFileRoot{{
		ID:         "sata",
		MountPoint: driveDir,
		Label:      "Test Drive",
		Filesystem: "ext4",
	}}
	fileRenameNoReplace = os.Rename

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	a := &Agent{
		life: agentLifecycle{
			cfg:    Config{DataDir: t.TempDir()},
			site:   site,
			ctx:    ctx,
			cancel: cancel,
		},
		ops: agentOpsLocks{
			lanSpeedSem: make(chan struct{}, 2),
		},
	}

	srv := httptest.NewUnstartedServer(a.routes())
	srv.Config.ReadHeaderTimeout = 150 * time.Millisecond
	srv.Config.ReadTimeout = 150 * time.Millisecond
	srv.Start()
	defer srv.Close()

	// 1. Slow active multipart file upload spanning ~400ms (> 2.5x ReadTimeout=150ms)
	// with uploadReadIdleTimeout shorter than total duration (120ms) to prove per-Read
	// deadline refresh keeps active uploads alive even through gzipMiddleware + auditWrites!
	uploadReadIdleTimeout = 120 * time.Millisecond
	expectedBytes := bytes.Repeat([]byte("synthetic-upload-chunk-0123456789abcdef\n"), 64)
	var bodyBuf bytes.Buffer
	mw := multipart.NewWriter(&bodyBuf)
	part, err := mw.CreateFormFile("file", "slow-payload.bin")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := part.Write(expectedBytes); err != nil {
		t.Fatal(err)
	}
	if err := mw.Close(); err != nil {
		t.Fatal(err)
	}
	rawMultipart := bodyBuf.Bytes()
	chunkSize := len(rawMultipart) / 10
	if chunkSize < 1 {
		chunkSize = 1
	}

	tr := &throttledReader{
		data:      rawMultipart,
		chunkSize: chunkSize,
		delay:     42 * time.Millisecond, // ~10 chunks * 42ms ~= 420ms (> 2.5x 150ms ReadTimeout)
	}
	upReq, err := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/files/upload?root=sata&dir=/", tr)
	if err != nil {
		t.Fatal(err)
	}
	upReq.Host = "console.example"
	upReq.Header.Set("Origin", "http://console.example")
	upReq.Header.Set("Content-Type", mw.FormDataContentType())
	// Explicitly request gzip response to also exercise gzipResponseWriter.Unwrap() with ResponseController.
	upReq.Header.Set("Accept-Encoding", "gzip")

	start := time.Now()
	resp, err := srv.Client().Do(upReq)
	elapsed := time.Since(start)
	if err != nil {
		t.Fatalf("slow upload failed after %v: %v", elapsed, err)
	}
	defer resp.Body.Close()
	if elapsed < 350*time.Millisecond {
		t.Fatalf("expected slow upload to span >350ms (>2.3x ReadTimeout), took %v", elapsed)
	}
	if resp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(resp.Body)
		t.Fatalf("slow upload status=%d (elapsed=%v), body=%s", resp.StatusCode, elapsed, string(b))
	}
	savedBytes, err := os.ReadFile(filepath.Join(driveDir, "slow-payload.bin"))
	if err != nil {
		t.Fatalf("read saved upload file: %v", err)
	}
	if !bytes.Equal(savedBytes, expectedBytes) {
		t.Fatalf("saved bytes mismatch: got %d bytes, want %d bytes", len(savedBytes), len(expectedBytes))
	}

	// 2. Slow active LAN speed upload spanning ~400ms (> 2.5x ReadTimeout=150ms) succeeds with exact byte count.
	lanPayload := bytes.Repeat([]byte("S"), 4096)
	lanTR := &throttledReader{
		data:      lanPayload,
		chunkSize: 410,
		delay:     42 * time.Millisecond,
	}
	lanReq, err := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/lan-speed/up", lanTR)
	if err != nil {
		t.Fatal(err)
	}
	lanReq.Host = "console.example"
	lanReq.Header.Set("Origin", "http://console.example")
	lanResp, err := srv.Client().Do(lanReq)
	if err != nil {
		t.Fatalf("slow lan-speed/up failed: %v", err)
	}
	defer lanResp.Body.Close()
	if lanResp.StatusCode != http.StatusOK {
		b, _ := io.ReadAll(lanResp.Body)
		t.Fatalf("slow lan-speed/up status=%d, body=%s", lanResp.StatusCode, string(b))
	}
	var lanJSON struct {
		OK    bool  `json:"ok"`
		Bytes int64 `json:"bytes"`
	}
	if err := json.NewDecoder(lanResp.Body).Decode(&lanJSON); err != nil {
		t.Fatalf("decode lan-speed/up response: %v", err)
	}
	if !lanJSON.OK || lanJSON.Bytes != int64(len(lanPayload)) {
		t.Fatalf("unexpected lan-speed/up response: %+v (want bytes=%d)", lanJSON, len(lanPayload))
	}

	// 3. A normal non-upload POST that stalls >200ms MUST fail cleanly under ReadTimeout=150ms.
	releaseStall := make(chan struct{})
	defer close(releaseStall)
	stallReq, err := http.NewRequest(http.MethodPost, srv.URL+"/api/v1/files/mkdir", &stallingReader{
		prefix:  []byte(`{"root":"sata","dir":"/","name":"`),
		release: releaseStall,
	})
	if err != nil {
		t.Fatal(err)
	}
	stallReq.Host = "console.example"
	stallReq.Header.Set("Origin", "http://console.example")
	stallReq.Header.Set("Content-Type", "application/json")

	stallClient := &http.Client{Timeout: 2 * time.Second}
	stallStart := time.Now()
	stallResp, stallErr := stallClient.Do(stallReq)
	stallElapsed := time.Since(stallStart)
	if stallErr == nil {
		defer stallResp.Body.Close()
		bodyBytes, _ := io.ReadAll(stallResp.Body)
		if stallResp.StatusCode == http.StatusOK {
			t.Fatalf("stalled non-upload POST unexpectedly succeeded: %s", string(bodyBytes))
		}
		if stallResp.StatusCode < 400 || !strings.Contains(string(bodyBytes), `"ok":false`) {
			t.Fatalf("stalled non-upload POST expected 4xx/5xx error JSON, got %d: %s", stallResp.StatusCode, string(bodyBytes))
		}
	}
	if stallElapsed > 1500*time.Millisecond {
		t.Fatalf("stalled non-upload POST did not time out promptly (took %v)", stallElapsed)
	}
}
