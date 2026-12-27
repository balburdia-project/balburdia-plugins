package main

import (
	"bufio"
	"bytes"
	"context"
	"encoding/binary"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pion/webrtc/v4/pkg/media"
	"github.com/pion/webrtc/v4/pkg/media/oggreader"
)

// 3-byte 20ms stereo Opus DTX silence frame matches libopus -ac 2 and keeps browser WebRTC jitter buffers alive during pauses/seeks.
var opusSilenceFrame = []byte{0xFC, 0xFF, 0xFE}

type videoQualityProfile struct {
	MaxHeight    int
	VideoBitrate int
}

func resolveVideoQualityProfile(q string) (string, videoQualityProfile) {
	switch strings.ToLower(strings.TrimSpace(q)) {
	case "480p":
		return "480p", videoQualityProfile{MaxHeight: 480, VideoBitrate: 1500000}
	case "1080p":
		return "1080p", videoQualityProfile{MaxHeight: 1080, VideoBitrate: 4000000}
	default:
		return "720p", videoQualityProfile{MaxHeight: 720, VideoBitrate: 2500000}
	}
}

func clampKeepaliveDuration(d time.Duration) time.Duration {
	if d < 33*time.Millisecond {
		return 33 * time.Millisecond
	}
	if d > 2*time.Second {
		return 2 * time.Second
	}
	return d
}

type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

type avSyncClock struct {
	mu             sync.Mutex
	hasAudio       bool
	started        bool
	base           time.Time
	lastVideoMedia time.Duration
	lastAudioMedia time.Duration
}

func newAVSyncClock(hasAudio bool) *avSyncClock {
	return &avSyncClock{hasAudio: hasAudio}
}

func (c *avSyncClock) StartAt(now time.Time) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.started {
		c.base = now
		c.started = true
	}
	return c.base
}

func (c *avSyncClock) DisableAudio() {
	c.mu.Lock()
	c.hasAudio = false
	c.mu.Unlock()
}

// TargetAt computes the wall-clock deadline for a frame/sample while advancing the shared
// base clock only when all active streams lag together (preventing relative A/V drift).
func (c *avSyncClock) TargetAt(now time.Time, mediaPos time.Duration, isVideo bool) time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	if !c.started {
		c.base = now
		c.started = true
	}
	if isVideo {
		if mediaPos > c.lastVideoMedia {
			c.lastVideoMedia = mediaPos
		}
	} else {
		if mediaPos > c.lastAudioMedia {
			c.lastAudioMedia = mediaPos
		}
	}

	const maxSharedStall = 500 * time.Millisecond
	videoLag := now.Sub(c.base.Add(c.lastVideoMedia))
	if !c.hasAudio {
		if videoLag > maxSharedStall {
			c.base = c.base.Add(videoLag)
		}
		return c.base.Add(mediaPos)
	}
	audioLag := now.Sub(c.base.Add(c.lastAudioMedia))
	if videoLag > maxSharedStall && audioLag > maxSharedStall {
		shift := min(videoLag, audioLag)
		c.base = c.base.Add(shift)
	}
	return c.base.Add(mediaPos)
}

func sleepUntilCtx(ctx context.Context, target time.Time) bool {
	d := time.Until(target)
	if d <= 0 {
		return ctx.Err() == nil
	}
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-t.C:
		return ctx.Err() == nil
	case <-ctx.Done():
		return false
	}
}

func findAnnexBStartCode(data []byte, from int) (idx int, prefixLen int) {
	n := len(data)
	for i := from; i+2 < n; i++ {
		if data[i] == 0 && data[i+1] == 0 {
			if data[i+2] == 1 {
				return i, 3
			}
			if i+3 < n && data[i+2] == 0 && data[i+3] == 1 {
				return i, 4
			}
		}
	}
	return -1, 0
}

func isH264IDR(au []byte) bool {
	pos := 0
	for {
		idx, pLen := findAnnexBStartCode(au, pos)
		if idx < 0 || idx+pLen >= len(au) {
			break
		}
		if (au[idx+pLen] & 0x1F) == 5 {
			return true
		}
		pos = idx + pLen
	}
	return false
}

func splitH264AccessUnits(r io.Reader, onAU func([]byte) error) error {
	br := bufio.NewReaderSize(r, 256*1024)
	var acc []byte
	var currentAU bytes.Buffer
	hasVCL := false
	readBuf := make([]byte, 64*1024)

	flushAU := func() error {
		if currentAU.Len() == 0 {
			return nil
		}
		auCopy := make([]byte, currentAU.Len())
		copy(auCopy, currentAU.Bytes())
		currentAU.Reset()
		hasVCL = false
		return onAU(auCopy)
	}

	processNAL := func(nalWithPrefix []byte, prefixLen int) error {
		if len(nalWithPrefix) <= prefixLen {
			return nil
		}
		payload := nalWithPrefix[prefixLen:]
		nalType := payload[0] & 0x1F
		isVCL := nalType == 1 || nalType == 5
		isHeader := nalType == 6 || nalType == 7 || nalType == 8 || nalType == 9

		if hasVCL {
			if isHeader {
				if err := flushAU(); err != nil {
					return err
				}
			} else if isVCL && len(payload) >= 2 && (payload[1]&0x80) != 0 {
				if err := flushAU(); err != nil {
					return err
				}
			}
		}

		currentAU.Write(nalWithPrefix)
		if isVCL {
			hasVCL = true
		}
		return nil
	}

	for {
		n, rErr := br.Read(readBuf)
		if n > 0 {
			acc = append(acc, readBuf[:n]...)
			for {
				startIdx, startLen := findAnnexBStartCode(acc, 0)
				if startIdx < 0 {
					if len(acc) > 4 {
						acc = acc[len(acc)-4:]
					}
					break
				}
				nextIdx, _ := findAnnexBStartCode(acc, startIdx+startLen)
				if nextIdx < 0 {
					if startIdx > 0 {
						acc = acc[startIdx:]
					}
					break
				}
				if err := processNAL(acc[startIdx:nextIdx], startLen); err != nil {
					return err
				}
				acc = acc[nextIdx:]
			}
		}
		if rErr != nil {
			if rErr == io.EOF {
				if startIdx, startLen := findAnnexBStartCode(acc, 0); startIdx >= 0 && startIdx+startLen < len(acc) {
					if err := processNAL(acc[startIdx:], startLen); err != nil {
						return err
					}
				}
				return flushAU()
			}
			return rErr
		}
	}
}

func buildYTDLPVideoFormatSelector(maxHeight int) string {
	if maxHeight <= 0 {
		maxHeight = 720
	}
	return fmt.Sprintf(
		"bestvideo[height<=%d][fps<=30][vcodec^=avc1]+bestaudio[ext=webm]/bestvideo[height<=%d][fps<=30]+bestaudio/best[height<=%d]/best",
		maxHeight,
		maxHeight,
		maxHeight,
	)
}

func buildYouTubeAVFFmpegArgs(
	videoURL, audioURL, videoTCPURL, audioTCPURL string,
	maxHeight, videoBitrate, fps, startSec int,
) []string {
	return buildYouTubeAVFFmpegArgsWithSubtitle(videoURL, audioURL, videoTCPURL, audioTCPURL, maxHeight, videoBitrate, fps, startSec, "", "")
}

func buildYouTubeAVFFmpegArgsWithSubtitle(
	videoURL, audioURL, videoTCPURL, audioTCPURL string,
	maxHeight, videoBitrate, fps, startSec int,
	localSubtitlePath, fontsDir string,
) []string {
	if fps <= 0 || fps > 30 {
		fps = 30
	}
	gop := fps
	bitrateStr := strconv.Itoa(videoBitrate)
	bufSizeStr := strconv.Itoa(videoBitrate * 2)
	vf := fmt.Sprintf("scale=-2:'min(%d,ih)'", maxHeight)
	if cleanSub := strings.TrimSpace(localSubtitlePath); cleanSub != "" {
		subFilter := fmt.Sprintf("subtitles=filename=%s:charenc=UTF-8", escapeFFmpegFilterPath(cleanSub))
		if cleanFonts := strings.TrimSpace(fontsDir); cleanFonts != "" {
			subFilter += fmt.Sprintf(":fontsdir=%s:force_style='FontName=Go,Bold=1,FontSize=20,PrimaryColour=&H00FFFFFF,OutlineColour=&H00000000,BorderStyle=1,Outline=2,Shadow=1,MarginV=22'", escapeFFmpegFilterPath(cleanFonts))
		} else {
			subFilter += ":force_style='FontSize=20,PrimaryColour=&H00FFFFFF,OutlineColour=&H00000000,BorderStyle=1,Outline=2,Shadow=1,MarginV=22'"
		}
		vf = fmt.Sprintf("scale=-2:'min(%d,ih)',setpts=PTS-STARTPTS,%s", maxHeight, subFilter)
	}
	af := "aresample=async=1000:first_pts=0"

	appendInputArgs := func(args []string, mediaURL string) []string {
		args = append(args,
			"-reconnect", "1",
			"-reconnect_streamed", "1",
			"-reconnect_on_network_error", "1",
			"-reconnect_on_http_error", "4xx,5xx",
			"-reconnect_delay_max", "5",
		)
		if startSec > 0 {
			args = append(args, "-ss", strconv.Itoa(startSec))
		}
		return append(args, "-i", mediaURL)
	}

	args := []string{
		"-hide_banner",
		"-loglevel", "error",
		"-fflags", "+genpts",
		"-probesize", "2097152",
		"-analyzeduration", "4000000",
		"-thread_queue_size", "1024",
	}
	args = appendInputArgs(args, videoURL)

	audioMap := "0:a:0?"
	if strings.TrimSpace(audioURL) != "" {
		args = append(args, "-thread_queue_size", "1024")
		args = appendInputArgs(args, audioURL)
		audioMap = "1:a:0"
	}

	args = append(args,
		"-map", "0:v:0",
		"-vf", vf,
		"-c:v", "libx264",
		"-preset", "ultrafast",
		"-tune", "zerolatency",
		"-profile:v", "baseline",
		"-level", "4.1",
		"-pix_fmt", "yuv420p",
		"-slices", "1",
		"-g", strconv.Itoa(gop),
		"-keyint_min", strconv.Itoa(gop),
		"-sc_threshold", "0",
		"-bf", "0",
		"-x264-params", "repeat-headers=1",
		"-b:v", bitrateStr,
		"-maxrate", bitrateStr,
		"-bufsize", bufSizeStr,
		"-vsync", "cfr",
		"-r", strconv.Itoa(fps),
		"-avoid_negative_ts", "make_zero",
		"-max_muxing_queue_size", "1024",
		"-f", "h264",
		videoTCPURL,
		"-map", audioMap,
		"-af", af,
		"-ac", "2",
		"-ar", "48000",
		"-f", "s16le",
		audioTCPURL,
	)
	return args
}

func (vp *VoicePlayer) runYTDLPResolveVideo(ctx context.Context, ytdlp, target, cookiesPath string, maxHeight int, audioLang string, extraArgs ...string) (string, string, error) {
	selector := buildYTDLPVideoFormatSelectorWithAudio(maxHeight, audioLang)
	args := []string{
		"-f", selector,
		"--no-playlist",
		"-g",
		"--no-warnings",
	}
	args = append(args, detectYTDLPRuntimeFlags(ytdlp)...)
	args = append(args, extraArgs...)
	if isYouTubeTarget(target) && hasCookiesFile(cookiesPath) {
		args = append(args, "--cookies", cookiesPath)
	}
	args = append(args, target)

	cmd := exec.CommandContext(ctx, ytdlp, args...)
	var stderr bytes.Buffer
	cmd.Stderr = &stderr
	out, err := cmd.Output()
	if err != nil {
		return "", "", fmt.Errorf("yt-dlp video falhou: %v (%s)", err, strings.TrimSpace(stderr.String()))
	}

	var urls []string
	for _, line := range strings.Split(string(out), "\n") {
		u := strings.TrimSpace(line)
		if strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "https://") {
			urls = append(urls, u)
		}
	}
	if len(urls) == 0 {
		return "", "", fmt.Errorf("yt-dlp nao retornou URL de video valida")
	}
	if len(urls) == 1 {
		return urls[0], "", nil
	}
	return urls[0], urls[1], nil
}

func (vp *VoicePlayer) invalidateCachedVideoURL(trackURL string) {
	key := strings.TrimSpace(trackURL)
	vp.mu.Lock()
	if key == "" || vp.cachedVideoTrackURL == key {
		vp.cachedVideoTrackURL = ""
		vp.cachedVideoQuality = ""
		vp.cachedVideoAudioLang = ""
		vp.cachedVideoURL = ""
		vp.cachedVideoAudioURL = ""
		vp.cachedVideoExp = time.Time{}
	}
	vp.mu.Unlock()
}

func (vp *VoicePlayer) resolveStreamVideoURLsWithCache(ctx context.Context, trackURL, quality, audioLang string) (string, string, bool, error) {
	normQual, prof := resolveVideoQualityProfile(quality)
	cleanLang := sanitizeAudioLang(audioLang)
	key := strings.TrimSpace(trackURL)
	vp.mu.Lock()
	if key != "" && vp.cachedVideoTrackURL == key && vp.cachedVideoQuality == normQual && vp.cachedVideoAudioLang == cleanLang && vp.cachedVideoURL != "" && time.Now().Before(vp.cachedVideoExp) {
		vURL := vp.cachedVideoURL
		aURL := vp.cachedVideoAudioURL
		vp.mu.Unlock()
		log.Printf("[youtube-music] [stream] Usando URL de video em cache (%s)", normQual)
		return vURL, aURL, true, nil
	}
	vp.mu.Unlock()

	if cleanLang != "" {
		log.Printf("[youtube-music] [stream] Resolvendo stream de video (%s, audio=%s) via yt-dlp", normQual, cleanLang)
	} else {
		log.Printf("[youtube-music] [stream] Resolvendo stream de video (%s) via yt-dlp", normQual)
	}

	ytdlp := vp.ytdlpPathFn()
	if ytdlp == "" {
		return "", "", false, fmt.Errorf("yt-dlp nao encontrado no servidor")
	}

	target := key
	if !strings.HasPrefix(strings.ToLower(target), "http://") && !strings.HasPrefix(strings.ToLower(target), "https://") {
		target = "ytsearch1:" + target
	}

	isYT := isYouTubeTarget(target)
	cookiesPath := vp.cookiesPathFn()
	cookiesActive := isYT && hasCookiesFile(cookiesPath)
	fallbackClient := "youtube:player_client=android,ios,tv_embedded"
	if cookiesActive {
		fallbackClient = "youtube:player_client=web_safari,web,mweb"
	}

	var videoURL, audioURL string
	if v1, a1, err := vp.runYTDLPResolveVideo(ctx, ytdlp, target, cookiesPath, prof.MaxHeight, cleanLang); err == nil {
		videoURL, audioURL = v1, a1
	} else if !isYT {
		return "", "", false, err
	} else {
		if v2, a2, err2 := vp.runYTDLPResolveVideo(ctx, ytdlp, target, cookiesPath, prof.MaxHeight, cleanLang, "--extractor-args", fallbackClient); err2 == nil {
			videoURL, audioURL = v2, a2
		} else {
			combined := err.Error() + " " + err2.Error()
			if isYouTubeAgeRestrictedError(combined) {
				return "", "", false, fmt.Errorf(ageRestrictedMsg)
			}
			lowerCombined := strings.ToLower(combined)
			if strings.Contains(lowerCombined, "sign in") || strings.Contains(lowerCombined, "cookie") || strings.Contains(lowerCombined, "bot") {
				return "", "", false, fmt.Errorf("YouTube exigiu verificacao/cookies. Atualize o cookies.txt nas configuracoes do plugin")
			}
			return "", "", false, err
		}
	}

	if key != "" && videoURL != "" {
		vp.mu.Lock()
		vp.cachedVideoTrackURL = key
		vp.cachedVideoQuality = normQual
		vp.cachedVideoAudioLang = cleanLang
		vp.cachedVideoURL = videoURL
		vp.cachedVideoAudioURL = audioURL
		vp.cachedVideoExp = time.Now().Add(20 * time.Minute)
		vp.mu.Unlock()
	}
	return videoURL, audioURL, false, nil
}

// BeginPlaybackEpoch advances the playback/pause generation token so stale pause requests exit cleanly.
func (vp *VoicePlayer) BeginPlaybackEpoch() int64 {
	return vp.pauseGen.Add(1)
}

// ClearLastIDR clears any cached keyframe so a new track or resolution cannot replay an old frame.
func (vp *VoicePlayer) ClearLastIDR() {
	vp.mu.Lock()
	vp.lastIDR = nil
	vp.mu.Unlock()
}

// StopPauseLoop stops any active paused frozen-frame and silence refresher and waits for exit.
func (vp *VoicePlayer) StopPauseLoop() {
	vp.mu.Lock()
	cancel := vp.pauseCancel
	done := vp.pauseDone
	vp.pauseCancel = nil
	vp.pauseDone = nil
	vp.mu.Unlock()

	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

// StartPauseLoopForEpoch repeats the last IDR keyframe at ~1 FPS (when video is active) and sends stereo 20ms Opus silence frames while paused.
func (vp *VoicePlayer) StartPauseLoopForEpoch(epoch int64) {
	if vp.pauseGen.Load() != epoch {
		return
	}
	vp.StopPauseLoop()
	if vp.pauseGen.Load() != epoch {
		return
	}

	vp.mu.Lock()
	hasVideo := len(vp.lastIDR) > 0 && vp.videoTrack != nil
	hasAudio := vp.audioTrack != nil
	if (!hasVideo && !hasAudio) || vp.closing || vp.pauseGen.Load() != epoch {
		vp.mu.Unlock()
		return
	}
	var idr []byte
	vt := vp.videoTrack
	if hasVideo {
		idr = make([]byte, len(vp.lastIDR))
		copy(idr, vp.lastIDR)
	} else {
		vt = nil
	}
	at := vp.audioTrack
	pCtx, pCancel := context.WithCancel(context.Background())
	pDone := make(chan struct{})
	vp.pauseCancel = pCancel
	vp.pauseDone = pDone
	vp.mu.Unlock()

	go func() {
		defer close(pDone)
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()

		vp.SendSpeaking(false)

		// Emit one immediate keyframe without advancing video RTP timestamps by +1s.
		if hasVideo && vt != nil {
			vp.streamMu.Lock()
			if pCtx.Err() == nil && vp.pauseGen.Load() == epoch {
				_ = vt.WriteSample(media.Sample{Data: idr, Duration: 33 * time.Millisecond})
			}
			vp.streamMu.Unlock()
		}

		lastVideoWrite := time.Now()
		lastAudioWrite := time.Now()
		for {
			select {
			case <-pCtx.Done():
				return
			case <-ticker.C:
				if vp.pauseGen.Load() != epoch {
					return
				}
				now := time.Now()
				videoElapsed := now.Sub(lastVideoWrite)
				emitVideo := hasVideo && vt != nil && videoElapsed >= time.Second
				audioSteps := 0
				if at != nil {
					audioSteps = int(now.Sub(lastAudioWrite) / (20 * time.Millisecond))
					if audioSteps > 5 {
						audioSteps = 5
					}
				}
				if !emitVideo && audioSteps == 0 {
					continue
				}
				vp.streamMu.Lock()
				if pCtx.Err() != nil || vp.pauseGen.Load() != epoch {
					vp.streamMu.Unlock()
					return
				}
				var wErr error
				if emitVideo {
					wErr = vt.WriteSample(media.Sample{
						Data:     idr,
						Duration: clampKeepaliveDuration(videoElapsed),
					})
					if wErr == nil {
						lastVideoWrite = now
					}
				}
				if wErr == nil && at != nil && audioSteps > 0 {
					for i := 0; i < audioSteps; i++ {
						wErr = at.WriteSample(media.Sample{Data: opusSilenceFrame, Duration: 20 * time.Millisecond})
						if wErr != nil {
							break
						}
						lastAudioWrite = lastAudioWrite.Add(20 * time.Millisecond)
					}
				}
				vp.streamMu.Unlock()
				if wErr != nil {
					return
				}
			}
		}
	}()
}

func (vp *VoicePlayer) PlayVideoStream(
	ctx context.Context,
	trackURL, quality string,
	volumePercent, startSec int,
	onProgressSec func(sec int),
) (wroteAnyFrame bool, finishedNormally bool, err error) {
	return vp.PlayVideoStreamWithOptions(ctx, trackURL, quality, "", "", "", volumePercent, startSec, onProgressSec)
}

func (vp *VoicePlayer) PlayVideoStreamWithOptions(
	ctx context.Context,
	trackURL, quality, audioLang, localSubtitlePath, fontsDir string,
	volumePercent, startSec int,
	onProgressSec func(sec int),
) (wroteAnyFrame bool, finishedNormally bool, err error) {
	vp.BeginPlaybackEpoch()
	vp.StopPauseLoop()
	vp.streamMu.Lock()
	defer vp.streamMu.Unlock()

	if ctx.Err() != nil {
		return false, false, nil
	}

	vp.SetVolume(volumePercent)

	ffmpegPath := findFFmpegBinary()
	if ffmpegPath == "" {
		return false, false, fmt.Errorf("ffmpeg nao encontrado no servidor")
	}

	videoURL, audioURL, _, err := vp.resolveStreamVideoURLsWithCache(ctx, trackURL, quality, audioLang)
	if err != nil {
		return false, false, err
	}

	wroteAny, finishedNormally, err := vp.playVideoWithResolvedURLsLocked(ctx, ffmpegPath, videoURL, audioURL, quality, localSubtitlePath, fontsDir, startSec, onProgressSec)
	if err != nil && !wroteAny && ctx.Err() == nil {
		log.Printf("[youtube-music] [stream] Falha ao abrir video (%v) - tentando novamente a mesma URL", err)
		select {
		case <-ctx.Done():
			return false, false, nil
		case <-time.After(400 * time.Millisecond):
		}
		wroteAny, finishedNormally, err = vp.playVideoWithResolvedURLsLocked(ctx, ffmpegPath, videoURL, audioURL, quality, localSubtitlePath, fontsDir, startSec, onProgressSec)
	}
	if err != nil && !wroteAny && ctx.Err() == nil {
		log.Printf("[youtube-music] [stream] Revalidando URLs de video via yt-dlp apos falha inicial (%v)", err)
		vp.invalidateCachedVideoURL(trackURL)
		freshV, freshA, _, resolveErr := vp.resolveStreamVideoURLsWithCache(ctx, trackURL, quality, audioLang)
		if resolveErr == nil && freshV != "" {
			wroteAnyFresh, finishedFresh, errFresh := vp.playVideoWithResolvedURLsLocked(ctx, ffmpegPath, freshV, freshA, quality, localSubtitlePath, fontsDir, startSec, onProgressSec)
			return wroteAny || wroteAnyFresh, finishedFresh, errFresh
		}
	}
	return wroteAny, finishedNormally, err
}

func (vp *VoicePlayer) playVideoWithResolvedURLsLocked(
	ctx context.Context,
	ffmpegPath, videoURL, audioURL, quality, localSubtitlePath, fontsDir string,
	startSec int,
	onProgressSec func(sec int),
) (wroteAnyFrame bool, finishedNormally bool, err error) {
	streamCtx, streamCancel := context.WithCancel(ctx)
	defer streamCancel()

	vp.mu.Lock()
	videoTrack := vp.videoTrack
	audioTrack := vp.audioTrack
	var cachedIDR []byte
	if len(vp.lastIDR) > 0 {
		cachedIDR = make([]byte, len(vp.lastIDR))
		copy(cachedIDR, vp.lastIDR)
	}
	vp.mu.Unlock()

	if videoTrack == nil || audioTrack == nil {
		return false, false, fmt.Errorf("tracks WebRTC de video/audio nao inicializadas")
	}

	_, prof := resolveVideoQualityProfile(quality)
	const fps = 30
	frameDur := time.Second / time.Duration(fps)

	// Keep WebRTC RTP audio clock alive with stereo 20ms Opus silence while FFmpeg seeks/opens.
	seekSilenceCtx, seekSilenceCancel := context.WithCancel(streamCtx)
	seekSilenceDone := make(chan struct{})
	var stopSeekSilenceOnce sync.Once
	stopSeekSilence := func() {
		stopSeekSilenceOnce.Do(func() {
			seekSilenceCancel()
			<-seekSilenceDone
		})
	}
	defer stopSeekSilence()

	go func() {
		defer close(seekSilenceDone)
		ticker := time.NewTicker(20 * time.Millisecond)
		defer ticker.Stop()
		lastAudioWrite := time.Now()
		for {
			select {
			case <-seekSilenceCtx.Done():
				return
			case <-ticker.C:
				if seekSilenceCtx.Err() != nil {
					return
				}
				now := time.Now()
				audioSteps := int(now.Sub(lastAudioWrite) / (20 * time.Millisecond))
				if audioSteps <= 0 {
					audioSteps = 1
				} else if audioSteps > 5 {
					audioSteps = 5
				}
				for i := 0; i < audioSteps; i++ {
					if wErr := audioTrack.WriteSample(media.Sample{
						Data:     opusSilenceFrame,
						Duration: 20 * time.Millisecond,
					}); wErr != nil {
						return
					}
					lastAudioWrite = lastAudioWrite.Add(20 * time.Millisecond)
				}
			}
		}
	}()

	// Keep last keyframe refreshed during seeks/toggles without advancing video RTP by +1s upfront.
	seekVideoCtx, seekVideoCancel := context.WithCancel(streamCtx)
	seekVideoDone := make(chan struct{})
	var stopSeekVideoOnce sync.Once
	stopSeekVideoKeepalive := func() {
		stopSeekVideoOnce.Do(func() {
			seekVideoCancel()
			<-seekVideoDone
		})
	}
	defer stopSeekVideoKeepalive()

	if len(cachedIDR) > 0 {
		go func(idr []byte) {
			defer close(seekVideoDone)
			select {
			case <-seekVideoCtx.Done():
				return
			case <-time.After(250 * time.Millisecond):
			}
			if wErr := videoTrack.WriteSample(media.Sample{Data: idr, Duration: 33 * time.Millisecond}); wErr != nil {
				return
			}
			lastVideoWrite := time.Now()
			ticker := time.NewTicker(1 * time.Second)
			defer ticker.Stop()
			for {
				select {
				case <-seekVideoCtx.Done():
					return
				case <-ticker.C:
					if seekVideoCtx.Err() != nil {
						return
					}
					now := time.Now()
					if wErr := videoTrack.WriteSample(media.Sample{
						Data:     idr,
						Duration: clampKeepaliveDuration(now.Sub(lastVideoWrite)),
					}); wErr != nil {
						return
					}
					lastVideoWrite = now
				}
			}
		}(cachedIDR)
	} else {
		close(seekVideoDone)
	}

	videoLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return false, false, err
	}
	defer videoLn.Close()

	audioLn, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return false, false, err
	}
	defer audioLn.Close()

	videoTCPURL := fmt.Sprintf("tcp://%s", videoLn.Addr().String())
	audioTCPURL := fmt.Sprintf("tcp://%s", audioLn.Addr().String())

	videoAcceptCh := make(chan net.Conn, 1)
	audioAcceptCh := make(chan net.Conn, 1)
	go func() {
		conn, acceptErr := videoLn.Accept()
		if acceptErr == nil {
			if tc, ok := conn.(*net.TCPConn); ok {
				_ = tc.SetNoDelay(true)
			}
			videoAcceptCh <- conn
		} else {
			close(videoAcceptCh)
		}
	}()
	go func() {
		conn, acceptErr := audioLn.Accept()
		if acceptErr == nil {
			if tc, ok := conn.(*net.TCPConn); ok {
				_ = tc.SetNoDelay(true)
			}
			audioAcceptCh <- conn
		} else {
			close(audioAcceptCh)
		}
	}()

	ingestArgs := buildYouTubeAVFFmpegArgsWithSubtitle(videoURL, audioURL, videoTCPURL, audioTCPURL, prof.MaxHeight, prof.VideoBitrate, fps, startSec, localSubtitlePath, fontsDir)

	opusEncArgs := []string{
		"-hide_banner",
		"-loglevel", "error",
		"-fflags", "+nobuffer",
		"-flags", "+low_delay",
		"-probesize", "32",
		"-analyzeduration", "0",
		"-f", "s16le",
		"-ar", "48000",
		"-ac", "2",
		"-i", "pipe:0",
		"-c:a", "libopus",
		"-b:a", "128k",
		"-frame_duration", "20",
		"-application", "audio",
		"-page_duration", "20000",
		"-flush_packets", "1",
		"-f", "ogg",
		"pipe:1",
	}

	cmdIngest := exec.Command(ffmpegPath, ingestArgs...)
	var ingestStderr syncBuffer
	cmdIngest.Stderr = &ingestStderr

	cmdOpus := exec.Command(ffmpegPath, opusEncArgs...)
	opusStdin, err := cmdOpus.StdinPipe()
	if err != nil {
		return false, false, err
	}
	opusStdout, err := cmdOpus.StdoutPipe()
	if err != nil {
		return false, false, err
	}
	var opusStderr syncBuffer
	cmdOpus.Stderr = &opusStderr

	if err := cmdOpus.Start(); err != nil {
		return false, false, fmt.Errorf("falha ao iniciar encoder opus ffmpeg: %w", err)
	}
	if err := cmdIngest.Start(); err != nil {
		if cmdOpus.Process != nil {
			_ = cmdOpus.Process.Kill()
		}
		_ = cmdOpus.Wait()
		return false, false, fmt.Errorf("falha ao iniciar stream video ffmpeg: %w", err)
	}

	doneWatch := make(chan struct{})
	go func() {
		select {
		case <-streamCtx.Done():
			if cmdIngest.Process != nil {
				_ = cmdIngest.Process.Kill()
			}
			if cmdOpus.Process != nil {
				_ = cmdOpus.Process.Kill()
			}
		case <-doneWatch:
		}
	}()

	defer func() {
		streamCancel()
		close(doneWatch)
		if cmdIngest.Process != nil {
			_ = cmdIngest.Process.Kill()
		}
		if cmdOpus.Process != nil {
			_ = cmdOpus.Process.Kill()
		}
		_ = cmdIngest.Wait()
		_ = cmdOpus.Wait()
	}()

	var videoConn, audioConn net.Conn
	openTimer := time.NewTimer(30 * time.Second)
	defer openTimer.Stop()

	vCh := videoAcceptCh
	aCh := audioAcceptCh
	for videoConn == nil {
		select {
		case conn, ok := <-vCh:
			if !ok {
				vCh = nil
				break
			}
			videoConn = conn
			vCh = nil
		case conn, ok := <-aCh:
			if ok {
				audioConn = conn
			}
			aCh = nil
		case <-streamCtx.Done():
			if audioConn != nil {
				_ = audioConn.Close()
			}
			return false, false, nil
		case <-openTimer.C:
			if audioConn != nil {
				_ = audioConn.Close()
			}
			errMsg := strings.TrimSpace(ingestStderr.String())
			if errMsg != "" {
				return false, false, fmt.Errorf("timeout ao abrir video do YouTube: %s", errMsg)
			}
			return false, false, fmt.Errorf("timeout ao abrir video do YouTube")
		}
		if vCh == nil && videoConn == nil {
			break
		}
	}
	if videoConn == nil {
		if audioConn != nil {
			_ = audioConn.Close()
		}
		return false, false, fmt.Errorf("conexao de video fechada antes de iniciar")
	}
	defer videoConn.Close()

	if audioConn == nil && aCh != nil {
		select {
		case conn, ok := <-aCh:
			if ok {
				audioConn = conn
			}
		case <-streamCtx.Done():
			return false, false, nil
		case <-time.After(5 * time.Second):
			log.Printf("[youtube-music] [stream] Aviso: stream sem conexao de audio apos 5s")
		}
	}
	if audioConn != nil {
		defer audioConn.Close()
	}

	videoReadyCh := make(chan struct{})
	var videoReadyOnce sync.Once
	audioReadyCh := make(chan struct{})
	var audioReadyOnce sync.Once
	clockReadyCh := make(chan struct{})
	var clockOnce sync.Once
	syncClock := newAVSyncClock(audioConn != nil)
	var baseClock time.Time
	setBaseClock := func() time.Time {
		clockOnce.Do(func() {
			baseClock = syncClock.StartAt(time.Now())
			close(clockReadyCh)
		})
		return baseClock
	}

	vp.SendSpeaking(true)
	defer vp.SendSpeaking(false)

	var wg sync.WaitGroup

	if audioConn != nil {
		wg.Add(1)
		go func(ac net.Conn) {
			defer wg.Done()
			defer opusStdin.Close()
			buf := make([]byte, 3840) // 20ms stereo 48kHz s16le
			carry := 0
			for {
				n, rErr := ac.Read(buf[carry:])
				total := carry + n
				even := total &^ 1
				if even > 0 {
					vol := vp.volumePercent.Load()
					if vol != 100 {
						gain := float64(vol) / 100.0
						for i := 0; i < even; i += 2 {
							sample := int16(binary.LittleEndian.Uint16(buf[i : i+2]))
							scaled := math.Round(float64(sample) * gain)
							if scaled > 32767 {
								scaled = 32767
							} else if scaled < -32768 {
								scaled = -32768
							}
							binary.LittleEndian.PutUint16(buf[i:i+2], uint16(int16(scaled)))
						}
					}
					if _, wErr := opusStdin.Write(buf[:even]); wErr != nil {
						return
					}
				}
				if even < total {
					buf[0] = buf[total-1]
					carry = 1
				} else {
					carry = 0
				}
				if rErr != nil {
					return
				}
			}
		}(audioConn)

		wg.Add(1)
		go func() {
			defer wg.Done()
			defer audioReadyOnce.Do(func() { close(audioReadyCh) })
			defer syncClock.DisableAudio()
			ogg, _, oggErr := oggreader.NewWith(opusStdout)
			if oggErr != nil {
				return
			}
			var lastGranule uint64
			var audioMediaPos time.Duration
			audioClockStarted := false
			for {
				if streamCtx.Err() != nil {
					return
				}
				pageData, pageHeader, readErr := ogg.ParseNextPage()
				if readErr != nil {
					return
				}
				if len(pageData) == 0 || bytes.HasPrefix(pageData, []byte("OpusHead")) || bytes.HasPrefix(pageData, []byte("OpusTags")) {
					continue
				}
				sampleDur := 20 * time.Millisecond
				if pageHeader != nil && pageHeader.GranulePosition > lastGranule && lastGranule > 0 {
					delta := pageHeader.GranulePosition - lastGranule
					calc := time.Duration(delta) * time.Second / 48000
					if calc >= 10*time.Millisecond && calc <= 120*time.Millisecond {
						sampleDur = calc
					}
				}
				if pageHeader != nil && pageHeader.GranulePosition > 0 {
					lastGranule = pageHeader.GranulePosition
				}

				if !audioClockStarted {
					audioReadyOnce.Do(func() { close(audioReadyCh) })
					select {
					case <-clockReadyCh:
					case <-time.After(4 * time.Second):
						setBaseClock()
					case <-streamCtx.Done():
						return
					}
					stopSeekSilence()
					_ = syncClock.TargetAt(time.Now(), 0, false)
					audioClockStarted = true
				} else {
					target := syncClock.TargetAt(time.Now(), audioMediaPos, false)
					if !sleepUntilCtx(streamCtx, target) {
						return
					}
				}

				if wErr := audioTrack.WriteSample(media.Sample{
					Data:     pageData,
					Duration: sampleDur,
				}); wErr != nil {
					return
				}
				audioMediaPos += sampleDur
			}
		}()
	} else {
		stopSeekSilence()
		syncClock.DisableAudio()
		audioReadyOnce.Do(func() { close(audioReadyCh) })
		_ = opusStdin.Close()
	}

	var frameCount int64
	lastReportedSec := startSec
	videoClockStarted := false
	videoErr := splitH264AccessUnits(videoConn, func(au []byte) error {
		if streamCtx.Err() != nil {
			return streamCtx.Err()
		}
		if isH264IDR(au) {
			idrCopy := make([]byte, len(au))
			copy(idrCopy, au)
			vp.mu.Lock()
			vp.lastIDR = idrCopy
			vp.mu.Unlock()
		}

		videoMediaPos := time.Duration(frameCount) * frameDur
		if !videoClockStarted {
			videoReadyOnce.Do(func() { close(videoReadyCh) })
			if audioConn != nil {
				select {
				case <-audioReadyCh:
				case <-time.After(2500 * time.Millisecond):
				case <-streamCtx.Done():
					return streamCtx.Err()
				}
			}
			setBaseClock()
			_ = syncClock.TargetAt(time.Now(), 0, true)
			videoClockStarted = true
			stopSeekVideoKeepalive()
		} else {
			target := syncClock.TargetAt(time.Now(), videoMediaPos, true)
			if !sleepUntilCtx(streamCtx, target) {
				return streamCtx.Err()
			}
		}

		if wErr := videoTrack.WriteSample(media.Sample{
			Data:     au,
			Duration: frameDur,
		}); wErr != nil {
			return wErr
		}
		if !wroteAnyFrame {
			wroteAnyFrame = true
			if onProgressSec != nil {
				onProgressSec(startSec)
			}
		}
		frameCount++
		curSec := startSec + int(frameCount/int64(fps))
		if curSec != lastReportedSec && onProgressSec != nil {
			lastReportedSec = curSec
			onProgressSec(curSec)
		}
		return nil
	})

	streamCancel()
	wg.Wait()

	if ctx.Err() != nil {
		return wroteAnyFrame, false, nil
	}
	if frameCount == 0 {
		errMsg := strings.TrimSpace(ingestStderr.String() + " " + opusStderr.String())
		if errMsg != "" {
			return false, false, fmt.Errorf("stream sem quadros de video: %s", errMsg)
		}
		if videoErr != nil && videoErr != io.EOF {
			return false, false, videoErr
		}
		return false, false, fmt.Errorf("stream sem quadros de video")
	}
	if videoErr != nil && videoErr != io.EOF {
		return true, true, nil
	}
	return true, true, nil
}

