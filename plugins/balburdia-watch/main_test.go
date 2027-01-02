package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/pion/webrtc/v4/pkg/media"
)

func TestValidateJellyfinBaseURL(t *testing.T) {
	cases := []struct {
		name     string
		rawURL   string
		serverID string
		wantErr  bool
		wantURL  string
	}{
		{
			name:     "official allows https domain",
			rawURL:   "https://jellyfin.example.com/",
			serverID: "official",
			wantErr:  false,
			wantURL:  "https://jellyfin.example.com",
		},
		{
			name:     "official allows local http",
			rawURL:   "http://127.0.0.1:8096/",
			serverID: "official",
			wantErr:  false,
			wantURL:  "http://127.0.0.1:8096",
		},
		{
			name:     "custom server rejects http",
			rawURL:   "http://jellyfin.example.com",
			serverID: "custom-server-1",
			wantErr:  true,
		},
		{
			name:     "custom server rejects loopback IP",
			rawURL:   "https://127.0.0.1:8096",
			serverID: "custom-server-1",
			wantErr:  true,
		},
		{
			name:     "custom server rejects private LAN IP",
			rawURL:   "https://192.168.1.50:8096",
			serverID: "custom-server-1",
			wantErr:  true,
		},
		{
			name:     "custom server rejects localhost",
			rawURL:   "https://localhost:8096",
			serverID: "custom-server-1",
			wantErr:  true,
		},
		{
			name:     "custom server allows public https domain",
			rawURL:   "https://cinema.example.org/media/",
			serverID: "custom-server-1",
			wantErr:  false,
			wantURL:  "https://cinema.example.org/media",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got, err := ValidateJellyfinBaseURL(tc.rawURL, tc.serverID)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("expected error, got nil (url=%q)", got)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if got != tc.wantURL {
				t.Fatalf("got %q, want %q", got, tc.wantURL)
			}
		})
	}
}

func TestBuildTranscodeStreamURL(t *testing.T) {
	uStr := BuildTranscodeStreamURL(
		"https://jellyfin.example.com/",
		"item123",
		"src456",
		"1080p",
		24,
		1,
		3,
		90,
		"bw_1",
		"balburdia-watch-dev1",
	)
	if strings.Contains(strings.ToLower(uStr), "api_key") {
		t.Fatalf("stream URL must not embed api_key: %s", uStr)
	}
	parsed, err := url.Parse(uStr)
	if err != nil {
		t.Fatalf("invalid generated URL: %v", err)
	}
	q := parsed.Query()
	if q.Get("DeviceId") != "balburdia-watch-dev1" || q.Get("PlaySessionId") != "bw_1" {
		t.Fatalf("expected DeviceId and PlaySessionId in URL, got device=%q session=%q", q.Get("DeviceId"), q.Get("PlaySessionId"))
	}
	if q.Get("CopyTimestamps") != "false" {
		t.Fatalf("expected CopyTimestamps=false, got %q", q.Get("CopyTimestamps"))
	}
	if q.Get("AudioCodec") != "opus" || q.Get("AudioSampleRate") != "48000" || q.Get("AudioBitrate") != "192000" {
		t.Fatalf("expected opus 48kHz 192k audio params, got codec=%q rate=%q bitrate=%q", q.Get("AudioCodec"), q.Get("AudioSampleRate"), q.Get("AudioBitrate"))
	}
	if q.Get("MaxHeight") != "1080" || q.Get("VideoBitrate") != "5000000" {
		t.Fatalf("unexpected quality params: height=%s bitrate=%s", q.Get("MaxHeight"), q.Get("VideoBitrate"))
	}
	expectedTiers := map[string][2]string{
		"480p":       {"480", "1500000"},
		"720p":       {"720", "3000000"},
		"720p_high":  {"720", "5000000"},
		"1080p":      {"1080", "5000000"},
		"1080p_high": {"1080", "8000000"},
		"1440p":      {"1440", "10000000"},
		"1440p_high": {"1440", "14000000"},
		"2160p":      {"2160", "16000000"},
		"2160p_high": {"2160", "24000000"},
	}
	for tier, want := range expectedTiers {
		tierURL := BuildTranscodeStreamURL("https://jellyfin.example.com", "item123", "src456", tier, 24, 1, -1, 0, "bw_t", "dev_t")
		p, pErr := url.Parse(tierURL)
		if pErr != nil {
			t.Fatalf("invalid url for tier %s: %v", tier, pErr)
		}
		if p.Query().Get("MaxHeight") != want[0] || p.Query().Get("VideoBitrate") != want[1] {
			t.Fatalf("tier %s mismatch: got height=%s bitrate=%s, want height=%s bitrate=%s",
				tier, p.Query().Get("MaxHeight"), p.Query().Get("VideoBitrate"), want[0], want[1])
		}
	}
	if q.Get("SubtitleMethod") != "Encode" || q.Get("SubtitleStreamIndex") != "3" {
		t.Fatalf("expected burned-in subtitle index 3, got method=%s index=%s", q.Get("SubtitleMethod"), q.Get("SubtitleStreamIndex"))
	}
	if q.Get("StartTimeTicks") != "900000000" {
		t.Fatalf("unexpected StartTimeTicks: %s", q.Get("StartTimeTicks"))
	}

	noSubStr := BuildTranscodeStreamURL("https://jellyfin.example.com", "item123", "src456", "720p", 24, 1, -1, 0, "bw_2", "balburdia-watch-dev2")
	parsedNoSub, _ := url.Parse(noSubStr)
	if parsedNoSub.Query().Get("SubtitleMethod") != "" {
		t.Fatalf("did not expect SubtitleMethod when subtitle index is -1")
	}
	s1 := newPlaySessionID()
	s2 := newPlaySessionID()
	if s1 == "" || s1 == s2 || !strings.HasPrefix(s1, "bw_") {
		t.Fatalf("expected distinct random PlaySessionId values, got %q and %q", s1, s2)
	}
}

func TestH264AnnexBAccessUnitSplitter(t *testing.T) {
	// Frame 1: AUD(9) + SPS(7) + PPS(8) + IDR(5, first_mb_in_slice=0)
	// Frame 2: Non-IDR P-frame(1, first_mb_in_slice=0)
	var sampleStream bytes.Buffer
	sampleStream.Write([]byte{0x00, 0x00, 0x00, 0x01, 0x09, 0x10})             // AUD
	sampleStream.Write([]byte{0x00, 0x00, 0x00, 0x01, 0x67, 0x42, 0xe0, 0x1f}) // SPS
	sampleStream.Write([]byte{0x00, 0x00, 0x00, 0x01, 0x68, 0xce, 0x3c, 0x80}) // PPS
	sampleStream.Write([]byte{0x00, 0x00, 0x00, 0x01, 0x65, 0x88, 0x84, 0x21}) // IDR
	sampleStream.Write([]byte{0x00, 0x00, 0x00, 0x01, 0x41, 0x9a, 0x22, 0x11}) // P-frame

	var aus [][]byte
	err := splitH264AccessUnits(&sampleStream, func(au []byte) error {
		aus = append(aus, au)
		return nil
	})
	if err != nil {
		t.Fatalf("splitter returned error: %v", err)
	}
	if len(aus) != 2 {
		t.Fatalf("expected 2 access units, got %d", len(aus))
	}
	if !bytes.Contains(aus[0], []byte{0x67, 0x42}) || !bytes.Contains(aus[0], []byte{0x65, 0x88}) {
		t.Fatalf("expected first AU to contain SPS+PPS+IDR")
	}
	if !bytes.Contains(aus[1], []byte{0x41, 0x9a}) {
		t.Fatalf("expected second AU to contain P-frame NAL")
	}
}

func TestBuildJellyfinAuthHeader(t *testing.T) {
	hdr := buildJellyfinAuthHeader("  sample-key-123  ", "balburdia-watch-abc")
	if !strings.Contains(hdr, `MediaBrowser Token="sample-key-123"`) {
		t.Fatalf("expected MediaBrowser Token in header, got: %s", hdr)
	}
	if !strings.Contains(hdr, `Client="Balburdia Watch"`) || !strings.Contains(hdr, `DeviceId="balburdia-watch-abc"`) {
		t.Fatalf("expected Client and DeviceId fields in header, got: %s", hdr)
	}
}

func TestIsH264IDR(t *testing.T) {
	idrAU := []byte{0x00, 0x00, 0x00, 0x01, 0x67, 0x42, 0x00, 0x00, 0x00, 0x01, 0x65, 0x88, 0x84}
	if !isH264IDR(idrAU) {
		t.Fatalf("expected isH264IDR to return true for SPS+IDR AU")
	}
	pFrameAU := []byte{0x00, 0x00, 0x00, 0x01, 0x41, 0x9a, 0x22}
	if isH264IDR(pFrameAU) {
		t.Fatalf("expected isH264IDR to return false for non-IDR P-frame")
	}
}

func TestIsValidJellyfinItemID(t *testing.T) {
	valid := []string{"abc123", "ITEM_01-xyz", "706cdc4d494960d3d38075a34e1a2dac"}
	for _, id := range valid {
		if !isValidJellyfinItemID(id) {
			t.Fatalf("expected valid item id %q", id)
		}
	}
	invalid := []string{"", "   ", "../etc/passwd", "a/b", "id?x=1", "id#frag", strings.Repeat("a", 81)}
	for _, id := range invalid {
		if isValidJellyfinItemID(id) {
			t.Fatalf("expected invalid item id %q", id)
		}
	}
}

func TestBuildPosterURLProxyFormat(t *testing.T) {
	c := NewJellyfinClient()
	c.SetProxyMeta("balburdia-watch", "srv_custom_1")
	c.Configure("https://secret-jellyfin.example.com", "super-secret-api-key", "")

	got := c.BuildPosterURL("item_ABC-123")
	if !strings.HasPrefix(got, "/api/plugins/balburdia-watch/poster?") {
		t.Fatalf("unexpected proxy poster URL format: %s", got)
	}
	if strings.Contains(got, "secret-jellyfin.example.com") || strings.Contains(got, "super-secret-api-key") {
		t.Fatalf("poster URL must not expose jellyfin host or api key: %s", got)
	}
	parsed, err := url.Parse(got)
	if err != nil {
		t.Fatalf("invalid proxy poster URL: %v", err)
	}
	q := parsed.Query()
	if q.Get("item_id") != "item_ABC-123" || q.Get("server_id") != "srv_custom_1" {
		t.Fatalf("unexpected proxy poster query params: %v", q)
	}
	if bad := c.BuildPosterURL("../bad"); bad != "" {
		t.Fatalf("expected empty URL for invalid item id, got %q", bad)
	}
}

func TestLocalStreamAuthProxy(t *testing.T) {
	var seenAuth, seenEmby string
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		seenAuth = r.Header.Get("Authorization")
		seenEmby = r.Header.Get("X-Emby-Token")
		w.Header().Set("Content-Type", "video/x-matroska")
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("mock-mkv-bytes"))
	}))
	defer upstream.Close()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()

	proxyURL, closeProxy, err := startLocalStreamAuthProxy(ctx, upstream.URL+"/Videos/123/stream.mkv", "jf-secret-key", "dev-1")
	if err != nil {
		t.Fatalf("startLocalStreamAuthProxy failed: %v", err)
	}
	defer closeProxy()

	if !strings.HasPrefix(proxyURL, "http://127.0.0.1:") {
		t.Fatalf("expected loopback proxyURL, got %q", proxyURL)
	}
	if strings.Contains(proxyURL, "jf-secret-key") || strings.Contains(proxyURL, upstream.URL) {
		t.Fatalf("proxyURL leaked api key or upstream host: %q", proxyURL)
	}

	resp, err := http.Get(proxyURL)
	if err != nil {
		t.Fatalf("GET proxyURL failed: %v", err)
	}
	body, _ := io.ReadAll(resp.Body)
	_ = resp.Body.Close()

	if resp.StatusCode != http.StatusOK || string(body) != "mock-mkv-bytes" {
		t.Fatalf("unexpected proxy response: status=%d body=%q", resp.StatusCode, string(body))
	}
	if !strings.Contains(seenAuth, `Token="jf-secret-key"`) || seenEmby != "jf-secret-key" {
		t.Fatalf("expected auth headers upstream, got Authorization=%q X-Emby-Token=%q", seenAuth, seenEmby)
	}

	parsed, _ := url.Parse(proxyURL)
	wrongResp, err := http.Get(fmt.Sprintf("%s://%s/stream/wrong", parsed.Scheme, parsed.Host))
	if err != nil {
		t.Fatalf("GET wrong path failed: %v", err)
	}
	_ = wrongResp.Body.Close()
	if wrongResp.StatusCode != http.StatusNotFound {
		t.Fatalf("expected 404 on wrong path, got %d", wrongResp.StatusCode)
	}

	closeProxy()
	if _, err := http.Get(proxyURL); err == nil {
		t.Fatalf("expected error after proxy shutdown")
	}
}

func TestIsWatchableCollectionType(t *testing.T) {
	for _, allowed := range []string{"movies", "tvshows", "homevideos", "mixed", "boxsets", ""} {
		if !isWatchableCollectionType(allowed) {
			t.Fatalf("expected watchable collection type %q", allowed)
		}
	}
	for _, skipped := range []string{"music", "books", "audiobooks", "playlists", "livetv", "photos"} {
		if isWatchableCollectionType(skipped) {
			t.Fatalf("expected non-watchable collection type %q", skipped)
		}
	}
}

func TestParseCatalogSearchInput(t *testing.T) {
	q, lib, sort, start, lim := parseCatalogSearchInput("  batman begins  ")
	if q != "batman begins" || lib != "" || sort != "recent" || start != 0 || lim != 20 {
		t.Fatalf("plain string parse mismatch: q=%q lib=%q sort=%q start=%d lim=%d", q, lib, sort, start, lim)
	}

	q, lib, sort, start, lim = parseCatalogSearchInput(`{"query":"matrix","library_id":"lib_01","sort":"az","start_index":40,"limit":999}`)
	if q != "matrix" || lib != "lib_01" || sort != "az" || start != 40 || lim != 50 {
		t.Fatalf("json parse mismatch: q=%q lib=%q sort=%q start=%d lim=%d", q, lib, sort, start, lim)
	}

	_, badLib, badSort, badStart, badLim := parseCatalogSearchInput(`{"library_id":"../bad","sort":"other","start_index":-5,"limit":0}`)
	if badLib != "" || badSort != "recent" || badStart != 0 || badLim != 20 {
		t.Fatalf("clamping mismatch: lib=%q sort=%q start=%d lim=%d", badLib, badSort, badStart, badLim)
	}
}

func TestBuildIngestFFmpegArgs(t *testing.T) {
	args := buildIngestFFmpegArgs("http://127.0.0.1:9999/stream/abc", "tcp://127.0.0.1:10001", "tcp://127.0.0.1:10002", 1080, 4000000, 30)
	joined := strings.Join(args, " ")

	if strings.Contains(joined, "nobuffer") {
		t.Fatalf("ingest args must not contain nobuffer flag (breaks initial IDR probing on Matroska): %s", joined)
	}
	if !strings.Contains(joined, "-fflags +genpts") {
		t.Fatalf("expected -fflags +genpts in ingest args, got: %s", joined)
	}
	inputIdx := -1
	for i := 0; i < len(args)-1; i++ {
		if args[i] == "-i" {
			inputIdx = i
			break
		}
	}
	if inputIdx <= 0 {
		t.Fatalf("expected -i argument in ingest args")
	}
	preInput := strings.Join(args[:inputIdx], " ")
	if strings.Contains(preInput, "low_delay") {
		t.Fatalf("did not expect -flags +low_delay before -i: %s", preInput)
	}
	if !strings.Contains(preInput, "-probesize 2097152") || !strings.Contains(preInput, "-analyzeduration 4000000") {
		t.Fatalf("expected bumped -probesize 2097152 and -analyzeduration 4000000 before -i: %s", preInput)
	}
	if strings.Contains(joined, "setpts=PTS-STARTPTS") || strings.Contains(joined, "asetpts=PTS-STARTPTS") {
		t.Fatalf("ingest args must not apply independent setpts/asetpts offsets: %s", joined)
	}
	if !strings.Contains(joined, "-vf scale=-2:'min(1080,ih)'") {
		t.Fatalf("expected scale video filter without independent setpts, got: %s", joined)
	}
	if !strings.Contains(joined, "-af aresample=async=1000:first_pts=0") {
		t.Fatalf("expected aresample=async=1000:first_pts=0 audio filter, got: %s", joined)
	}
}

func TestVideoEncoderAndH264LevelArgs(t *testing.T) {
	if h264LevelForHeight(720) != "4.1" || h264LevelForHeight(1080) != "4.1" {
		t.Fatalf("expected level 4.1 for 720p/1080p")
	}
	if h264LevelForHeight(1440) != "5.0" {
		t.Fatalf("expected level 5.0 for 1440p")
	}
	if h264LevelForHeight(2160) != "5.1" {
		t.Fatalf("expected level 5.1 for 2160p")
	}
	if normalizeVideoEncoder(" NVENC ") != "nvenc" || normalizeVideoEncoder("bogus") != "cpu" || normalizeVideoEncoder("AUTO") != "auto" {
		t.Fatalf("unexpected normalizeVideoEncoder behavior")
	}

	cpu4k := strings.Join(buildIngestFFmpegArgsWithEncoder("http://127.0.0.1:9/s", "tcp://127.0.0.1:1", "tcp://127.0.0.1:2", 2160, 16000000, 24, "", "cpu"), " ")
	if !strings.Contains(cpu4k, "-c:v libx264") || !strings.Contains(cpu4k, "-level 5.1") || !strings.Contains(cpu4k, "-bufsize 32000000") {
		t.Fatalf("unexpected CPU 4K args: %s", cpu4k)
	}

	cpu2k := strings.Join(buildIngestFFmpegArgsWithEncoder("http://127.0.0.1:9/s", "tcp://127.0.0.1:1", "tcp://127.0.0.1:2", 1440, 10000000, 24, "", "cpu"), " ")
	if !strings.Contains(cpu2k, "-level 5.0") || !strings.Contains(cpu2k, "-bufsize 20000000") {
		t.Fatalf("unexpected CPU 2K args: %s", cpu2k)
	}

	nvencArgs := strings.Join(buildIngestFFmpegArgsWithEncoder("http://127.0.0.1:9/s", "tcp://127.0.0.1:1", "tcp://127.0.0.1:2", 2160, 24000000, 24, "", "nvenc"), " ")
	if !strings.Contains(nvencArgs, "-c:v h264_nvenc") || !strings.Contains(nvencArgs, "-bf 0") || !strings.Contains(nvencArgs, "-forced-idr 1") || !strings.Contains(nvencArgs, "-level 5.1") || !strings.Contains(nvencArgs, "-bsf:v dump_extra=freq=keyframe") {
		t.Fatalf("unexpected NVENC args: %s", nvencArgs)
	}

	vaapiArgs := strings.Join(buildIngestFFmpegArgsWithEncoder("http://127.0.0.1:9/s", "tcp://127.0.0.1:1", "tcp://127.0.0.1:2", 1440, 14000000, 24, "", "vaapi"), " ")
	if !strings.Contains(vaapiArgs, "-vaapi_device /dev/dri/renderD128") || !strings.Contains(vaapiArgs, "-c:v h264_vaapi") || !strings.Contains(vaapiArgs, "format=nv12,hwupload") || !strings.Contains(vaapiArgs, "-level 5.0") {
		t.Fatalf("unexpected VAAPI args: %s", vaapiArgs)
	}

	qsvArgs := strings.Join(buildIngestFFmpegArgsWithEncoder("http://127.0.0.1:9/s", "tcp://127.0.0.1:1", "tcp://127.0.0.1:2", 2160, 16000000, 24, "", "qsv"), " ")
	if !strings.Contains(qsvArgs, "-c:v h264_qsv") || !strings.Contains(qsvArgs, "-bf 0") || !strings.Contains(qsvArgs, "-level 5.1") {
		t.Fatalf("unexpected QSV args: %s", qsvArgs)
	}
}

func TestSourceResolutionQualityFilteringAndClamp(t *testing.T) {
	cases := []struct {
		w, h int
		want int
	}{
		{0, 0, 0},
		{3840, 2160, 2160},
		{3840, 1600, 2160},
		{2560, 1440, 1440},
		{2560, 1080, 1440},
		{1920, 1080, 1080},
		{1920, 800, 1080},
		{1280, 720, 720},
		{1280, 536, 720},
		{640, 480, 480},
	}
	for _, tc := range cases {
		if got := effectiveSourceTierHeight(tc.w, tc.h); got != tc.want {
			t.Fatalf("effectiveSourceTierHeight(%d,%d)=%d, want %d", tc.w, tc.h, got, tc.want)
		}
	}

	opts1080 := availableQualityOptionsForHeight(1080)
	if len(opts1080) != 5 {
		t.Fatalf("expected 5 quality options for 1080p source, got %d: %+v", len(opts1080), opts1080)
	}
	for _, opt := range opts1080 {
		if strings.HasPrefix(opt.Value, "1440p") || strings.HasPrefix(opt.Value, "2160p") {
			t.Fatalf("1080p source must not expose %s", opt.Value)
		}
	}

	optsAll := availableQualityOptionsForHeight(0)
	if len(optsAll) != len(orderedQualityOptions) {
		t.Fatalf("expected all %d options for unknown resolution, got %d", len(orderedQualityOptions), len(optsAll))
	}

	opts4k := availableQualityOptionsForHeight(2160)
	if len(opts4k) != len(orderedQualityOptions) {
		t.Fatalf("expected all %d options for 4K source, got %d", len(orderedQualityOptions), len(opts4k))
	}

	if got := clampQualityForSource("2160p_high", 1080); got != "1080p_high" {
		t.Fatalf("clamp 2160p_high -> 1080 source = %q, want 1080p_high", got)
	}
	if got := clampQualityForSource("2160p", 1440); got != "1440p" {
		t.Fatalf("clamp 2160p -> 1440 source = %q, want 1440p", got)
	}
	if got := clampQualityForSource("1080p_high", 720); got != "720p_high" {
		t.Fatalf("clamp 1080p_high -> 720 source = %q, want 720p_high", got)
	}
	if got := clampQualityForSource("720p", 480); got != "480p" {
		t.Fatalf("clamp 720p -> 480 source = %q, want 480p", got)
	}
	if got := clampQualityForSource("2160p_high", 0); got != "2160p_high" {
		t.Fatalf("clamp with unknown source should keep requested value, got %q", got)
	}
}

func TestPauseEpochInvalidatesStalePauseLoop(t *testing.T) {
	ss := NewScreenStreamer("http://127.0.0.1:8080", "tok", "bot1", 80, nil)
	ss.mu.Lock()
	ss.lastIDR = []byte{0x00, 0x00, 0x00, 0x01, 0x65, 0x88}
	ss.mu.Unlock()

	staleEpoch := ss.BeginPlaybackEpoch()
	_ = ss.BeginPlaybackEpoch()

	ss.StartPauseLoopForEpoch(staleEpoch)

	ss.mu.Lock()
	hasPauseLoop := ss.pauseCancel != nil || ss.pauseDone != nil
	ss.mu.Unlock()
	if hasPauseLoop {
		ss.StopPauseLoop()
		t.Fatalf("expected stale pause epoch not to start pause loop")
	}
}

func TestAVSyncClockNoSingleStreamDrift(t *testing.T) {
	t0 := time.Unix(1700000000, 0)
	clk := newAVSyncClock(true)
	clk.StartAt(t0)

	// Video stays on time at t0+1s (1s of media), while audio stutters by 800ms (still at 200ms media).
	vTarget := clk.TargetAt(t0.Add(1000*time.Millisecond), 1000*time.Millisecond, true)
	aTarget := clk.TargetAt(t0.Add(1000*time.Millisecond), 200*time.Millisecond, false)
	if !vTarget.Equal(t0.Add(1000*time.Millisecond)) || !aTarget.Equal(t0.Add(200*time.Millisecond)) {
		t.Fatalf("single-stream stutter must not shift shared base clock: v=%v a=%v base=%v", vTarget.Sub(t0), aTarget.Sub(t0), clk.base.Sub(t0))
	}

	// Audio catches up to 1.2s at t0+1.2s, still zero shift to base.
	_ = clk.TargetAt(t0.Add(1200*time.Millisecond), 1200*time.Millisecond, false)

	// Both video and audio stall simultaneously (wall clock jumps to t0+2500ms while video=1s, audio=1.2s).
	// Shared base must shift forward by min(1500ms, 1300ms) = 1300ms without introducing relative A/V drift.
	vStallTarget := clk.TargetAt(t0.Add(2500*time.Millisecond), 1000*time.Millisecond, true)
	aStallTarget := clk.TargetAt(t0.Add(2500*time.Millisecond), 1200*time.Millisecond, false)
	wantShift := 1300 * time.Millisecond
	if got := clk.base.Sub(t0); got != wantShift {
		t.Fatalf("expected shared base shift %v on mutual stall, got %v", wantShift, got)
	}
	if aStallTarget.Sub(vStallTarget) != 200*time.Millisecond {
		t.Fatalf("expected preserved relative A/V delta of 200ms, got %v", aStallTarget.Sub(vStallTarget))
	}
}

func TestJumpQueueLockedRemovesSkippedItems(t *testing.T) {
	ep1 := WatchQueueTrack{ItemID: "ep1", Title: "Ep 1"}
	ep2 := WatchQueueTrack{ItemID: "ep2", Title: "Ep 2"}
	ep3 := WatchQueueTrack{ItemID: "ep3", Title: "Ep 3"}
	ep4 := WatchQueueTrack{ItemID: "ep4", Title: "Ep 4"}

	eng := &WatchEngine{
		current:   &ep1,
		queue:     []WatchQueueTrack{ep2, ep3, ep4},
		queuePage: 2,
	}

	eng.mu.Lock()
	chosen, ok := eng.jumpQueueLocked(1) // Jump directly to Ep 3
	eng.mu.Unlock()

	if !ok || chosen.ItemID != "ep3" {
		t.Fatalf("expected to select ep3, got ok=%v item=%q", ok, chosen.ItemID)
	}
	if len(eng.queue) != 1 || eng.queue[0].ItemID != "ep4" {
		t.Fatalf("expected skipped ep2 removed and only ep4 left in queue, got %+v", eng.queue)
	}
	if len(eng.history) != 2 || eng.history[0].ItemID != "ep1" || eng.history[1].ItemID != "ep2" {
		t.Fatalf("expected [ep1, ep2] moved to history, got %+v", eng.history)
	}
	if eng.queuePage != 1 {
		t.Fatalf("expected queuePage reset to 1, got %d", eng.queuePage)
	}
}

func TestOpusSilenceFrameIsStereoAndKeepaliveClamped(t *testing.T) {
	if len(opusSilenceFrame) != 3 {
		t.Fatalf("expected 3-byte Opus silence frame, got %d bytes", len(opusSilenceFrame))
	}
	if opusSilenceFrame[0] != 0xFC || (opusSilenceFrame[0]&0x04) == 0 {
		t.Fatalf("expected stereo Opus TOC 0xFC (stereo bit set), got 0x%02X", opusSilenceFrame[0])
	}
	if got := clampKeepaliveDuration(5 * time.Millisecond); got != 33*time.Millisecond {
		t.Fatalf("expected minimum keepalive clamp 33ms, got %v", got)
	}
	if got := clampKeepaliveDuration(5 * time.Second); got != 2*time.Second {
		t.Fatalf("expected maximum keepalive clamp 2s, got %v", got)
	}
	if got := clampKeepaliveDuration(1 * time.Second); got != 1*time.Second {
		t.Fatalf("expected 1s duration unchanged, got %v", got)
	}
}

func TestIsTextSubtitleCodec(t *testing.T) {
	for _, tc := range []struct {
		codec  string
		isText bool
		want   bool
	}{
		{"srt", false, true},
		{"subrip", false, true},
		{"ass", false, true},
		{"ssa", false, true},
		{"webvtt", false, true},
		{"mov_text", false, true},
		{"pgssub", false, false},
		{"hdmv_pgs_subtitle", false, false},
		{"dvdsub", false, false},
		{"dvd_subtitle", false, false},
		{"unknown", true, true},
		{"unknown", false, false},
	} {
		if got := isTextSubtitleCodec(tc.codec, tc.isText); got != tc.want {
			t.Fatalf("isTextSubtitleCodec(%q, %v) = %v, want %v", tc.codec, tc.isText, got, tc.want)
		}
	}
}

func TestShiftSubtitleDataSRT(t *testing.T) {
	raw := "\xEF\xBB\xBF1\r\n00:00:05,000 --> 00:00:10,000\r\nPast line\r\n\r\n" +
		"2\r\n00:01:28,500 --> 00:01:35,250 align:middle\r\nOverlap line\r\n\r\n" +
		"3\r\n00:01:40,000 --> 00:01:45,500\r\nFuture line\r\n"

	// Zero offset keeps all cues and strips BOM/CRLF.
	zeroOut, ok := shiftSubtitleData([]byte(raw), "srt", 0)
	if !ok || bytes.HasPrefix(zeroOut, []byte{0xEF, 0xBB, 0xBF}) || bytes.Contains(zeroOut, []byte("\r")) {
		t.Fatalf("expected BOM/CRLF stripped with ok=true, got ok=%v", ok)
	}
	if !strings.Contains(string(zeroOut), "Past line") {
		t.Fatalf("expected Past line preserved at offset 0")
	}

	// Shift by 90s: cue 1 dropped, cue 2 clamped to 00:00:00,000 --> 00:00:05,250 align:middle, cue 3 shifted to 00:00:10,000 --> 00:00:15,500.
	shifted, ok := shiftSubtitleData([]byte(raw), "srt", 90)
	if !ok {
		t.Fatalf("expected hasEvents=true")
	}
	s := string(shifted)
	if strings.Contains(s, "Past line") {
		t.Fatalf("expected Past line dropped, got:\n%s", s)
	}
	if !strings.Contains(s, "1\n00:00:00,000 --> 00:00:05,250 align:middle\nOverlap line") {
		t.Fatalf("unexpected overlap cue:\n%s", s)
	}
	if !strings.Contains(s, "2\n00:00:10,000 --> 00:00:15,500\nFuture line") {
		t.Fatalf("unexpected future cue:\n%s", s)
	}

	// Shift past end returns hasEvents=false.
	if out, has := shiftSubtitleData([]byte(raw), "srt", 500); has || out != nil {
		t.Fatalf("expected hasEvents=false when shifted past end, got has=%v out=%q", has, string(out))
	}
}

func TestShiftSubtitleDataASS(t *testing.T) {
	raw := "[Script Info]\r\nTitle: Test\r\n\r\n" +
		"[V4+ Styles]\r\nFormat: Name, Fontname\r\nStyle: Default,Arial\r\n\r\n" +
		"[Events]\r\n" +
		"Format: Layer, End, Start, Style, Text\r\n" +
		"Dialogue: 0,0:00:10.00,0:00:05.00,Default,Past\r\n" +
		"Dialogue: 0,0:01:32.50,0:01:28.00,Default,Overlap, with comma\r\n" +
		"Dialogue: 0,0:01:45.75,0:01:40.25,Default,Future\r\n"

	shifted, ok := shiftSubtitleData([]byte(raw), "ass", 90)
	if !ok {
		t.Fatalf("expected hasEvents=true for ASS")
	}
	s := string(shifted)
	if !strings.Contains(s, "[Script Info]") || !strings.Contains(s, "[V4+ Styles]") {
		t.Fatalf("expected headers preserved, got:\n%s", s)
	}
	if strings.Contains(s, "Past") {
		t.Fatalf("expected Past dialogue dropped, got:\n%s", s)
	}
	if !strings.Contains(s, "Dialogue: 0,0:00:02.50,0:00:00.00,Default,Overlap, with comma") {
		t.Fatalf("unexpected overlap ASS dialogue (custom Start/End order):\n%s", s)
	}
	if !strings.Contains(s, "Dialogue: 0,0:00:15.75,0:00:10.25,Default,Future") {
		t.Fatalf("unexpected future ASS dialogue:\n%s", s)
	}

	if _, has := shiftSubtitleData([]byte(raw), "ass", 500); has {
		t.Fatalf("expected hasEvents=false when ASS shifted past end")
	}
}

func TestDownloadSubtitleAndCache(t *testing.T) {
	hits := 0
	var lastPath, lastAuth, lastEmby string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		hits++
		lastPath = r.URL.Path
		lastAuth = r.Header.Get("Authorization")
		lastEmby = r.Header.Get("X-Emby-Token")
		if strings.HasSuffix(r.URL.Path, ".ass") {
			w.WriteHeader(http.StatusNotFound)
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("1\n00:00:01,000 --> 00:00:02,000\nOi\n"))
	}))
	defer srv.Close()

	c := NewJellyfinClient()
	c.Configure(srv.URL, "secret-sub-key", "")

	// ASS fails with 404 -> falls back to SRT.
	data, ext, err := c.DownloadSubtitle(context.Background(), "item1", "src1", 9, "ass")
	if err != nil {
		t.Fatalf("DownloadSubtitle failed: %v", err)
	}
	if ext != "srt" || !strings.Contains(string(data), "Oi") {
		t.Fatalf("expected fallback srt with 'Oi', got ext=%q data=%q", ext, string(data))
	}
	if hits != 2 || lastPath != "/Videos/item1/src1/Subtitles/9/0/Stream.srt" {
		t.Fatalf("expected 2 hits ending in .srt, got hits=%d path=%q", hits, lastPath)
	}
	if !strings.Contains(lastAuth, `Token="secret-sub-key"`) || lastEmby != "secret-sub-key" {
		t.Fatalf("missing auth headers: auth=%q emby=%q", lastAuth, lastEmby)
	}

	// Second call hits cache with zero extra HTTP requests.
	data2, ext2, err := c.DownloadSubtitle(context.Background(), "item1", "src1", 9, "ass")
	if err != nil || ext2 != "srt" || string(data2) != string(data) {
		t.Fatalf("cache call mismatch: err=%v ext=%q data=%q", err, ext2, string(data2))
	}
	if hits != 2 {
		t.Fatalf("expected cache hit with hits staying 2, got %d", hits)
	}
}

func TestBuildIngestFFmpegArgsWithSubtitle(t *testing.T) {
	subPath := `C:\Users\Test User\Temp\bw-sub-1,2;[3].ass`
	args := buildIngestFFmpegArgsWithSubtitle("http://127.0.0.1:9999/stream/abc", "tcp://127.0.0.1:10001", "tcp://127.0.0.1:10002", 1080, 4000000, 30, subPath)
	joined := strings.Join(args, " ")
	if strings.Contains(joined, "setpts=PTS-STARTPTS") || strings.Contains(joined, "asetpts=PTS-STARTPTS") {
		t.Fatalf("ingest args must not apply independent setpts/asetpts offsets: %s", joined)
	}
	wantVF := "scale=-2:'min(1080,ih)',subtitles=filename='C\\:/Users/Test User/Temp/bw-sub-1,2;[3].ass'"
	found := false
	for i := 0; i < len(args)-1; i++ {
		if args[i] == "-vf" && args[i+1] == wantVF {
			found = true
			break
		}
	}
	if !found {
		t.Fatalf("expected -vf %q in args: %v", wantVF, args)
	}
}

func TestFFmpegLocalSubtitleFilterSmoke(t *testing.T) {
	ffmpegPath := findFFmpegBinary()
	if ffmpegPath == "" || !ffmpegSupportsSubtitlesFilter(ffmpegPath) {
		t.Skip("ffmpeg with libass subtitles filter not available")
	}

	tmpDir := t.TempDir()
	srtPath := filepath.Join(tmpDir, "test sub,1.srt")
	assPath := filepath.Join(tmpDir, "test sub,1.ass")

	srtData := []byte("1\n00:00:00,000 --> 00:00:01,000\nSmoke SRT\n")
	assData := []byte("[Script Info]\nScriptType: v4.00+\n[V4+ Styles]\nFormat: Name, Fontname, Fontsize, PrimaryColour, SecondaryColour, OutlineColour, BackColour, Bold, Italic, Underline, StrikeOut, ScaleX, ScaleY, Spacing, Angle, BorderStyle, Outline, Shadow, Alignment, MarginL, MarginR, MarginV, Encoding\nStyle: Default,Arial,20,&H00FFFFFF,&H000000FF,&H00000000,&H00000000,0,0,0,0,100,100,0,0,1,2,0,2,10,10,10,1\n[Events]\nFormat: Layer, Start, End, Style, Name, MarginL, MarginR, MarginV, Effect, Text\nDialogue: 0,0:00:00.00,0:00:01.00,Default,,0,0,0,,Smoke ASS\n")

	if err := os.WriteFile(srtPath, srtData, 0600); err != nil {
		t.Fatalf("write srt: %v", err)
	}
	if err := os.WriteFile(assPath, assData, 0600); err != nil {
		t.Fatalf("write ass: %v", err)
	}

	for _, p := range []string{srtPath, assPath} {
		vf := fmt.Sprintf("scale=-2:'min(240,ih)',subtitles=filename=%s", escapeFFmpegFilterPath(p))
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		cmd := exec.CommandContext(ctx, ffmpegPath, "-hide_banner", "-loglevel", "error", "-f", "lavfi", "-i", "color=c=black:s=320x240:d=0.1", "-vf", vf, "-f", "null", "-")
		out, err := cmd.CombinedOutput()
		cancel()
		if err != nil {
			t.Fatalf("ffmpeg smoke failed for %s (vf=%q): %v\n%s", p, vf, err, string(out))
		}
	}
}

func TestScreenStreamerConnectionHealthCheck(t *testing.T) {
	ss := NewScreenStreamer("http://127.0.0.1:8080", "tok", "bot1", 80, nil)
	ss.mu.Lock()
	if ss.isConnectionHealthyLocked(false) {
		ss.mu.Unlock()
		t.Fatalf("expected unhealthy when wsAlive is false")
	}
	if ss.isConnectionHealthyLocked(true) {
		ss.mu.Unlock()
		t.Fatalf("expected unhealthy when pubPC/tracks are nil")
	}
	ss.screenTrackRemoved = true
	if ss.isConnectionHealthyLocked(true) {
		ss.mu.Unlock()
		t.Fatalf("expected unhealthy when screenTrackRemoved is true")
	}
	ss.mu.Unlock()
}

type fakeSampleWriter struct {
	mu      sync.Mutex
	samples []media.Sample
}

func (f *fakeSampleWriter) WriteSample(s media.Sample) error {
	f.mu.Lock()
	f.samples = append(f.samples, s)
	f.mu.Unlock()
	return nil
}

func (f *fakeSampleWriter) snapshot() []media.Sample {
	f.mu.Lock()
	defer f.mu.Unlock()
	out := make([]media.Sample, len(f.samples))
	copy(out, f.samples)
	return out
}

func absDuration(d time.Duration) time.Duration {
	if d < 0 {
		return -d
	}
	return d
}

func TestRTPClockReconcileAcrossMultipleSeeks(t *testing.T) {
	ss := NewScreenStreamer("http://127.0.0.1:8080", "tok", "bot1", 80, nil)
	vt := &fakeSampleWriter{}
	at := &fakeSampleWriter{}
	idr := []byte{0x00, 0x00, 0x00, 0x01, 0x65, 0x88}
	frameDur := time.Second / 30

	// Initial playback burst before first seek.
	for i := 0; i < 6; i++ {
		if err := ss.writeVideoSample(vt, idr, frameDur); err != nil {
			t.Fatalf("initial video write failed: %v", err)
		}
	}
	for i := 0; i < 10; i++ {
		if err := ss.writeAudioSample(at, opusSilenceFrame, opusFrameDuration); err != nil {
			t.Fatalf("initial audio write failed: %v", err)
		}
	}

	// Simulate PLI retransmit (Duration: 0) and confirm zero drift.
	vBeforePLI, _ := ss.rtpClockSnapshot()
	if err := ss.writeVideoSample(vt, idr, 0); err != nil {
		t.Fatalf("PLI write failed: %v", err)
	}
	vAfterPLI, _ := ss.rtpClockSnapshot()
	if vAfterPLI != vBeforePLI {
		t.Fatalf("PLI retransmit must not advance videoRTPDur: before=%v after=%v", vBeforePLI, vAfterPLI)
	}

	// Simulate 5 consecutive seeks of varying durations.
	seekDurations := []time.Duration{
		140 * time.Millisecond,
		530 * time.Millisecond,
		980 * time.Millisecond,
		260 * time.Millisecond,
		410 * time.Millisecond,
	}
	for idx, wait := range seekDurations {
		ctx, cancel := context.WithCancel(context.Background())
		_, stop := ss.startSeekKeepalive(ctx, vt, at, idr)
		time.Sleep(wait)
		stop()
		cancel()

		ss.reconcileRTPClocks(context.Background(), vt, at, idr, time.Time{})
		vDur, aDur := ss.rtpClockSnapshot()
		if diff := absDuration(vDur - aDur); diff >= opusFrameDuration {
			t.Fatalf("seek #%d (%v): expected |vDur-aDur| < 20ms, got v=%v a=%v diff=%v", idx+1, wait, vDur, aDur, diff)
		}

		// Brief normal playback + PLI between seeks.
		for i := 0; i < 3; i++ {
			_ = ss.writeVideoSample(vt, idr, frameDur)
		}
		for i := 0; i < 5; i++ {
			_ = ss.writeAudioSample(at, opusSilenceFrame, opusFrameDuration)
		}
		_ = ss.writeVideoSample(vt, idr, 0)
	}

	foundZeroDurPLI := false
	for _, s := range vt.snapshot() {
		if s.Duration > pauseVideoKeepaliveInterval {
			t.Fatalf("video sample duration exceeded pauseVideoKeepaliveInterval (%v): %v", pauseVideoKeepaliveInterval, s.Duration)
		}
		if s.Duration == 0 {
			foundZeroDurPLI = true
		}
	}
	if !foundZeroDurPLI {
		t.Fatalf("expected at least one PLI sample with Duration == 0")
	}
}

func TestReconcileRTPClocksBothDirections(t *testing.T) {
	ss := NewScreenStreamer("http://127.0.0.1:8080", "tok", "bot1", 80, nil)
	vt := &fakeSampleWriter{}
	at := &fakeSampleWriter{}
	idr := []byte{0x00, 0x00, 0x00, 0x01, 0x65, 0x88}

	// Case 1: video ahead of audio by 95ms.
	if err := ss.writeVideoSample(vt, idr, 95*time.Millisecond); err != nil {
		t.Fatalf("writeVideoSample failed: %v", err)
	}
	ss.reconcileRTPClocks(context.Background(), vt, at, idr, time.Time{})
	vDur, aDur := ss.rtpClockSnapshot()
	if diff := absDuration(vDur - aDur); diff >= opusFrameDuration {
		t.Fatalf("video-ahead reconcile failed: v=%v a=%v diff=%v", vDur, aDur, diff)
	}

	// Case 2: audio ahead of video by 260ms.
	ss.resetRTPClocks()
	vt = &fakeSampleWriter{}
	at = &fakeSampleWriter{}
	if err := ss.writeAudioSample(at, opusSilenceFrame, 260*time.Millisecond); err != nil {
		t.Fatalf("writeAudioSample failed: %v", err)
	}
	ss.reconcileRTPClocks(context.Background(), vt, at, idr, time.Time{})
	vDur, aDur = ss.rtpClockSnapshot()
	if diff := absDuration(vDur - aDur); diff >= opusFrameDuration {
		t.Fatalf("audio-ahead reconcile failed: v=%v a=%v diff=%v", vDur, aDur, diff)
	}
	for _, s := range vt.snapshot() {
		if s.Duration > seekVideoKeepaliveInterval {
			t.Fatalf("bridge video sample exceeded seekVideoKeepaliveInterval (%v): %v", seekVideoKeepaliveInterval, s.Duration)
		}
	}

	ss.resetRTPClocks()
	vDur, aDur = ss.rtpClockSnapshot()
	if vDur != 0 || aDur != 0 {
		t.Fatalf("expected resetRTPClocks to clear both clocks, got v=%v a=%v", vDur, aDur)
	}
}

func TestKeepaliveSkippedWhenNoCachedIDR(t *testing.T) {
	ss := NewScreenStreamer("http://127.0.0.1:8080", "tok", "bot1", 80, nil)
	vt := &fakeSampleWriter{}
	at := &fakeSampleWriter{}

	ctx, cancel := context.WithCancel(context.Background())
	_, stop := ss.startSeekKeepalive(ctx, vt, at, nil)
	time.Sleep(80 * time.Millisecond)
	stop()
	cancel()

	if len(vt.snapshot()) != 0 || len(at.snapshot()) != 0 {
		t.Fatalf("expected no keepalive samples when cachedIDR is empty, got video=%d audio=%d", len(vt.snapshot()), len(at.snapshot()))
	}
	vDur, aDur := ss.rtpClockSnapshot()
	if vDur != 0 || aDur != 0 {
		t.Fatalf("expected clocks to stay at 0 when cachedIDR is empty, got v=%v a=%v", vDur, aDur)
	}
}

func TestJellyfinPickRandomCatalogItem(t *testing.T) {
	var seenSort, seenParent string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.URL.Path == "/Users":
			_, _ = w.Write([]byte(`[{"Id":"u1","Name":"Admin","Policy":{"IsAdministrator":true}}]`))
		case r.URL.Path == "/Users/u1/Items":
			seenSort = r.URL.Query().Get("SortBy")
			seenParent = r.URL.Query().Get("ParentId")
			_, _ = w.Write([]byte(`{
				"Items": [
					{"Id":"mov1","Name":"Excluded Movie","Type":"Movie","ProductionYear":2020,"Overview":"old"},
					{"Id":"ser2","Name":"Picked Series","Type":"Series","ProductionYear":2024,"Overview":"sinopse"}
				]
			}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := NewJellyfinClient()
	client.Configure(srv.URL, "key", "")
	item, err := client.PickRandomCatalogItem(context.Background(), "lib123", "mov1")
	if err != nil {
		t.Fatalf("PickRandomCatalogItem failed: %v", err)
	}
	if seenSort != "Random" {
		t.Fatalf("expected SortBy=Random, got %q", seenSort)
	}
	if seenParent != "lib123" {
		t.Fatalf("expected ParentId=lib123, got %q", seenParent)
	}
	if item.ItemID != "ser2" || item.Kind != "Series" || item.Overview != "sinopse" {
		t.Fatalf("expected ser2 (excluding mov1), got %+v", item)
	}
}

func TestJellyfinResolveFirstEpisodeSkipsSpecials(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/Users":
			_, _ = w.Write([]byte(`[{"Id":"u1","Name":"Admin","Policy":{"IsAdministrator":true}}]`))
		case "/Shows/ser1/Seasons":
			_, _ = w.Write([]byte(`{
				"Items": [
					{"Id":"season0","Name":"Specials","IndexNumber":0},
					{"Id":"season2","Name":"Season 2","IndexNumber":2},
					{"Id":"season1","Name":"Season 1","IndexNumber":1}
				]
			}`))
		case "/Shows/ser1/Episodes":
			if r.URL.Query().Get("seasonId") != "season1" {
				t.Errorf("expected seasonId=season1, got %q", r.URL.Query().Get("seasonId"))
			}
			_, _ = w.Write([]byte(`{
				"Items": [
					{"Id":"ep1","Name":"Pilot","SeriesId":"ser1","SeasonId":"season1","ParentIndexNumber":1,"IndexNumber":1,"Overview":"first ep"},
					{"Id":"ep2","Name":"Second","SeriesId":"ser1","SeasonId":"season1","ParentIndexNumber":1,"IndexNumber":2,"Overview":"second ep"}
				]
			}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	client := NewJellyfinClient()
	client.Configure(srv.URL, "key", "")
	first, rest, err := client.ResolveFirstEpisodeOfSeries(context.Background(), "ser1")
	if err != nil {
		t.Fatalf("ResolveFirstEpisodeOfSeries failed: %v", err)
	}
	if first.ItemID != "ep1" || first.EpisodeCode != "S01E01" || first.Overview != "first ep" {
		t.Fatalf("unexpected first episode: %+v", first)
	}
	if len(rest) != 1 || rest[0].ItemID != "ep2" {
		t.Fatalf("unexpected remaining episodes: %+v", rest)
	}
}



