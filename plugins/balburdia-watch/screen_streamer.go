package main

import (
	"bufio"
	"bytes"
	"context"
	"crypto/subtle"
	"crypto/tls"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/gorilla/websocket"
	"github.com/pion/rtcp"
	"github.com/pion/webrtc/v4"
	"github.com/pion/webrtc/v4/pkg/media"
	"github.com/pion/webrtc/v4/pkg/media/oggreader"
)

type ScreenStreamer struct {
	apiURL    string
	botToken  string
	botUserID string

	mu                 sync.Mutex
	streamMu           sync.Mutex
	wsMu               sync.Mutex
	wsConn             *websocket.Conn
	pubPC              *webrtc.PeerConnection
	videoTrack         *webrtc.TrackLocalStaticSample
	audioTrack         *webrtc.TrackLocalStaticSample
	channelID          string
	channelName        string
	answerCh           chan string
	pendingIce         []webrtc.ICECandidateInit
	remoteDescReady    bool
	iceConnectedCh     chan struct{}
	iceClosedOnce      bool
	botSeenInRoom      bool
	closing            bool
	screenTrackRemoved bool
	lastIDR            []byte
	pauseCancel        context.CancelFunc
	pauseDone          chan struct{}

	rtpMu       sync.Mutex
	videoRTPDur time.Duration
	audioRTPDur time.Duration

	pauseGen              atomic.Int64
	lastPLISent           atomic.Int64
	volumePercent         atomic.Int32
	videoEncoder          string
	onRoomOccupancyChange func(botPresent bool, humanCount int)
}

type sampleWriter interface {
	WriteSample(media.Sample) error
}

const (
	opusFrameDuration           = 20 * time.Millisecond
	seekVideoKeepaliveInterval  = 100 * time.Millisecond
	pauseVideoKeepaliveInterval = 200 * time.Millisecond
)

// 3-byte 20ms stereo Opus DTX silence frame matches libopus -ac 2 and keeps browser WebRTC jitter buffers alive during seeks/pause.
var opusSilenceFrame = []byte{0xFC, 0xFF, 0xFE}

func (ss *ScreenStreamer) resetRTPClocks() {
	ss.rtpMu.Lock()
	ss.videoRTPDur = 0
	ss.audioRTPDur = 0
	ss.rtpMu.Unlock()
}

func (ss *ScreenStreamer) rtpClockSnapshot() (videoDur, audioDur time.Duration) {
	ss.rtpMu.Lock()
	videoDur = ss.videoRTPDur
	audioDur = ss.audioRTPDur
	ss.rtpMu.Unlock()
	return videoDur, audioDur
}

func (ss *ScreenStreamer) writeVideoSample(vt sampleWriter, data []byte, dur time.Duration) error {
	if vt == nil {
		return nil
	}
	err := vt.WriteSample(media.Sample{Data: data, Duration: dur})
	if err == nil && dur > 0 {
		ss.rtpMu.Lock()
		ss.videoRTPDur += dur
		ss.rtpMu.Unlock()
	}
	return err
}

func (ss *ScreenStreamer) writeAudioSample(at sampleWriter, data []byte, dur time.Duration) error {
	if at == nil {
		return nil
	}
	err := at.WriteSample(media.Sample{Data: data, Duration: dur})
	if err == nil && dur > 0 {
		ss.rtpMu.Lock()
		ss.audioRTPDur += dur
		ss.rtpMu.Unlock()
	}
	return err
}

func (ss *ScreenStreamer) runSyncedKeepaliveLoop(
	ctx context.Context,
	vt, at sampleWriter,
	idr []byte,
	videoInterval time.Duration,
	wallBase *time.Time,
	checkActive func() bool,
	withStreamLock bool,
) {
	if videoInterval <= 0 {
		videoInterval = seekVideoKeepaliveInterval
	}
	vDur, aDur := ss.rtpClockSnapshot()
	anchorDur := max(vDur, aDur)
	*wallBase = time.Now().Add(-anchorDur)

	lastTick := time.Now()
	emitStep := func(now time.Time) bool {
		if gap := now.Sub(lastTick); gap > 250*time.Millisecond {
			*wallBase = wallBase.Add(gap - opusFrameDuration)
		}
		lastTick = now
		targetDur := now.Sub(*wallBase)
		vCur, aCur := ss.rtpClockSnapshot()
		needVideo := vt != nil && len(idr) > 0 && vCur <= targetDur
		audioSteps := 0
		if at != nil && aCur+opusFrameDuration <= targetDur {
			audioSteps = int((targetDur - aCur) / opusFrameDuration)
			if audioSteps > 5 {
				audioSteps = 5
			}
		}
		if !needVideo && audioSteps == 0 {
			return true
		}
		if withStreamLock {
			ss.streamMu.Lock()
			defer ss.streamMu.Unlock()
		}
		if ctx.Err() != nil || (checkActive != nil && !checkActive()) {
			return false
		}
		if needVideo {
			if err := ss.writeVideoSample(vt, idr, videoInterval); err != nil {
				return false
			}
		}
		if audioSteps > 0 {
			for i := 0; i < audioSteps; i++ {
				if err := ss.writeAudioSample(at, opusSilenceFrame, opusFrameDuration); err != nil {
					return false
				}
			}
		}
		return true
	}

	if !emitStep(time.Now()) {
		return
	}
	ticker := time.NewTicker(opusFrameDuration)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case now := <-ticker.C:
			if checkActive != nil && !checkActive() {
				return
			}
			if !emitStep(now) {
				return
			}
		}
	}
}

func (ss *ScreenStreamer) startSeekKeepalive(
	parentCtx context.Context,
	vt, at sampleWriter,
	cachedIDR []byte,
) (*time.Time, func()) {
	wallBase := new(time.Time)
	if len(cachedIDR) == 0 {
		return wallBase, func() {}
	}
	idr := make([]byte, len(cachedIDR))
	copy(idr, cachedIDR)
	kCtx, kCancel := context.WithCancel(parentCtx)
	kDone := make(chan struct{})
	go func() {
		defer close(kDone)
		ss.runSyncedKeepaliveLoop(kCtx, vt, at, idr, seekVideoKeepaliveInterval, wallBase, nil, false)
	}()
	var stopOnce sync.Once
	stop := func() {
		stopOnce.Do(func() {
			kCancel()
			<-kDone
		})
	}
	return wallBase, stop
}

func (ss *ScreenStreamer) reconcileRTPClocks(
	ctx context.Context,
	vt, at sampleWriter,
	fallbackIDR []byte,
	wallBase time.Time,
) {
	vDur, aDur := ss.rtpClockSnapshot()
	if vDur > aDur {
		for at != nil && vDur-aDur >= opusFrameDuration && ctx.Err() == nil {
			if !wallBase.IsZero() {
				target := wallBase.Add(aDur + opusFrameDuration)
				if wait := time.Until(target); wait > 0 && wait <= 250*time.Millisecond {
					if !sleepUntilCtx(ctx, target) {
						return
					}
				}
			}
			if err := ss.writeAudioSample(at, opusSilenceFrame, opusFrameDuration); err != nil {
				break
			}
			_, aDur = ss.rtpClockSnapshot()
		}
		if !wallBase.IsZero() && ctx.Err() == nil {
			target := wallBase.Add(vDur)
			if wait := time.Until(target); wait > 0 && wait <= 100*time.Millisecond {
				_ = sleepUntilCtx(ctx, target)
			}
		}
		return
	}
	if aDur > vDur && vt != nil && len(fallbackIDR) > 0 {
		for aDur-vDur >= opusFrameDuration && ctx.Err() == nil {
			step := aDur - vDur
			if step > seekVideoKeepaliveInterval {
				step = seekVideoKeepaliveInterval
			}
			if err := ss.writeVideoSample(vt, fallbackIDR, step); err != nil {
				break
			}
			vDur, _ = ss.rtpClockSnapshot()
		}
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

func NewScreenStreamer(
	apiURL, botToken, botUserID string,
	defaultVolume int,
	onRoomOccupancyChange func(botPresent bool, humanCount int),
) *ScreenStreamer {
	if defaultVolume < 10 {
		defaultVolume = 80
	}
	ss := &ScreenStreamer{
		apiURL:                strings.TrimRight(apiURL, "/"),
		botToken:              botToken,
		botUserID:             botUserID,
		videoEncoder:          "cpu",
		onRoomOccupancyChange: onRoomOccupancyChange,
	}
	ss.volumePercent.Store(int32(defaultVolume))
	return ss
}

func (ss *ScreenStreamer) SetVideoEncoder(mode string) {
	ss.mu.Lock()
	ss.videoEncoder = normalizeVideoEncoder(mode)
	ss.mu.Unlock()
}

func (ss *ScreenStreamer) VideoEncoder() string {
	ss.mu.Lock()
	defer ss.mu.Unlock()
	return normalizeVideoEncoder(ss.videoEncoder)
}

func normalizeVideoEncoder(raw string) string {
	switch strings.ToLower(strings.TrimSpace(raw)) {
	case "auto":
		return "auto"
	case "nvenc":
		return "nvenc"
	case "vaapi":
		return "vaapi"
	case "qsv":
		return "qsv"
	default:
		return "cpu"
	}
}

func h264LevelForHeight(maxHeight int) string {
	if maxHeight >= 2160 {
		return "5.1"
	}
	if maxHeight >= 1440 {
		return "5.0"
	}
	return "4.1"
}

var (
	ffmpegEncodersCacheMu sync.Mutex
	ffmpegEncodersCache   = map[string]map[string]bool{}
)

func ffmpegSupportsEncoder(ffmpegPath, encoderName string) bool {
	if strings.TrimSpace(ffmpegPath) == "" || strings.TrimSpace(encoderName) == "" {
		return false
	}
	ffmpegEncodersCacheMu.Lock()
	if cached, ok := ffmpegEncodersCache[ffmpegPath]; ok {
		supported := cached[encoderName]
		ffmpegEncodersCacheMu.Unlock()
		return supported
	}
	ffmpegEncodersCacheMu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, ffmpegPath, "-hide_banner", "-encoders").CombinedOutput()
	supportedMap := map[string]bool{}
	if err == nil || len(out) > 0 {
		for _, line := range strings.Split(string(out), "\n") {
			fields := strings.Fields(line)
			if len(fields) >= 2 && strings.HasPrefix(fields[0], "V") {
				supportedMap[fields[1]] = true
			}
		}
	}

	ffmpegEncodersCacheMu.Lock()
	ffmpegEncodersCache[ffmpegPath] = supportedMap
	ffmpegEncodersCacheMu.Unlock()
	return supportedMap[encoderName]
}

func resolveEffectiveVideoEncoder(ffmpegPath, requested string) string {
	mode := normalizeVideoEncoder(requested)
	switch mode {
	case "cpu":
		return "cpu"
	case "nvenc":
		if ffmpegSupportsEncoder(ffmpegPath, "h264_nvenc") {
			return "nvenc"
		}
		log.Printf("[balburdia-watch] [stream] Aviso: h264_nvenc nao disponivel no FFmpeg; usando CPU (libx264)")
		return "cpu"
	case "vaapi":
		if ffmpegSupportsEncoder(ffmpegPath, "h264_vaapi") {
			return "vaapi"
		}
		log.Printf("[balburdia-watch] [stream] Aviso: h264_vaapi nao disponivel no FFmpeg; usando CPU (libx264)")
		return "cpu"
	case "qsv":
		if ffmpegSupportsEncoder(ffmpegPath, "h264_qsv") {
			return "qsv"
		}
		log.Printf("[balburdia-watch] [stream] Aviso: h264_qsv nao disponivel no FFmpeg; usando CPU (libx264)")
		return "cpu"
	case "auto":
		if ffmpegSupportsEncoder(ffmpegPath, "h264_nvenc") {
			return "nvenc"
		}
		if ffmpegSupportsEncoder(ffmpegPath, "h264_qsv") {
			return "qsv"
		}
		if ffmpegSupportsEncoder(ffmpegPath, "h264_vaapi") {
			return "vaapi"
		}
		return "cpu"
	default:
		return "cpu"
	}
}

func (ss *ScreenStreamer) SetVolume(vol int) {
	if vol < 10 {
		vol = 10
	}
	if vol > 150 {
		vol = 150
	}
	ss.volumePercent.Store(int32(vol))
}

func (ss *ScreenStreamer) buildWSURL() string {
	wsBase := ss.apiURL
	if strings.HasPrefix(wsBase, "https://") {
		wsBase = "wss://" + strings.TrimPrefix(wsBase, "https://")
	} else if strings.HasPrefix(wsBase, "http://") {
		wsBase = "ws://" + strings.TrimPrefix(wsBase, "http://")
	}
	return fmt.Sprintf("%s/ws?token=%s", wsBase, url.QueryEscape(ss.botToken))
}

func (ss *ScreenStreamer) sendWSJSON(msg interface{}) error {
	ss.wsMu.Lock()
	defer ss.wsMu.Unlock()
	if ss.wsConn == nil {
		return fmt.Errorf("websocket nao conectado")
	}
	return ss.wsConn.WriteJSON(msg)
}

func (ss *ScreenStreamer) SendScreenShareState(channelID string, sharing bool) {
	if strings.TrimSpace(channelID) == "" {
		return
	}
	ss.mu.Lock()
	if !sharing {
		ss.screenTrackRemoved = true
	} else {
		ss.screenTrackRemoved = false
	}
	ss.mu.Unlock()
	payload := map[string]interface{}{
		"channel_id":  channelID,
		"is_muted":    false,
		"is_deafened": true,
		"has_screen":  sharing,
		"has_camera":  false,
	}
	if sharing && ss.botUserID != "" {
		payload["screen_stream_id"] = "screen_" + ss.botUserID
	}
	_ = ss.sendWSJSON(map[string]interface{}{
		"type":    "voice_update",
		"payload": payload,
	})
}

func (ss *ScreenStreamer) isConnectionHealthyLocked(wsAlive bool) bool {
	if !wsAlive || ss.screenTrackRemoved || ss.pubPC == nil || ss.videoTrack == nil || ss.audioTrack == nil {
		return false
	}
	pcState := ss.pubPC.ConnectionState()
	if pcState == webrtc.PeerConnectionStateClosed ||
		pcState == webrtc.PeerConnectionStateFailed ||
		pcState == webrtc.PeerConnectionStateDisconnected {
		return false
	}
	iceState := ss.pubPC.ICEConnectionState()
	if iceState == webrtc.ICEConnectionStateClosed ||
		iceState == webrtc.ICEConnectionStateFailed ||
		iceState == webrtc.ICEConnectionStateDisconnected {
		return false
	}
	return true
}

func (ss *ScreenStreamer) EnsureConnected(channelID, channelName string) error {
	ss.mu.Lock()
	ss.wsMu.Lock()
	wsAlive := ss.wsConn != nil
	ss.wsMu.Unlock()
	alreadySame := ss.channelID == channelID && ss.isConnectionHealthyLocked(wsAlive)
	ss.mu.Unlock()

	if alreadySame {
		ss.SendScreenShareState(channelID, true)
		return nil
	}

	ss.Disconnect()

	dialer := websocket.Dialer{
		HandshakeTimeout: 10 * time.Second,
		TLSClientConfig: &tls.Config{
			InsecureSkipVerify: strings.HasPrefix(ss.apiURL, "https://127.0.0.1") || strings.HasPrefix(ss.apiURL, "https://localhost"),
		},
	}
	wsConn, resp, err := dialer.Dial(ss.buildWSURL(), nil)
	if err != nil {
		if resp != nil {
			raw, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
			_ = resp.Body.Close()
			return fmt.Errorf("falha ao conectar WS de voz (%d): %s", resp.StatusCode, strings.TrimSpace(string(raw)))
		}
		return fmt.Errorf("falha ao conectar WS de voz: %w", err)
	}

	settingEngine := webrtc.SettingEngine{}
	settingEngine.SetIncludeLoopbackCandidate(true)
	mediaEngine := &webrtc.MediaEngine{}
	if err := mediaEngine.RegisterDefaultCodecs(); err != nil {
		_ = wsConn.Close()
		return err
	}
	api := webrtc.NewAPI(
		webrtc.WithMediaEngine(mediaEngine),
		webrtc.WithSettingEngine(settingEngine),
	)

	webrtcCfg := webrtc.Configuration{
		ICEServers: []webrtc.ICEServer{
			{URLs: []string{"stun:stun.l.google.com:19302"}},
		},
	}
	pubPC, err := api.NewPeerConnection(webrtcCfg)
	if err != nil {
		_ = wsConn.Close()
		return err
	}

	videoTrack, err := webrtc.NewTrackLocalStaticSample(
		webrtc.RTPCodecCapability{
			MimeType:    webrtc.MimeTypeH264,
			ClockRate:   90000,
			SDPFmtpLine: "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f",
		},
		"video_screen",
		"screen_watch",
	)
	if err != nil {
		_ = pubPC.Close()
		_ = wsConn.Close()
		return err
	}

	audioTrack, err := webrtc.NewTrackLocalStaticSample(
		webrtc.RTPCodecCapability{
			MimeType:  webrtc.MimeTypeOpus,
			ClockRate: 48000,
			Channels:  2,
		},
		"audio_screen",
		"screen_watch",
	)
	if err != nil {
		_ = pubPC.Close()
		_ = wsConn.Close()
		return err
	}

	videoSender, err := pubPC.AddTrack(videoTrack)
	if err != nil {
		_ = pubPC.Close()
		_ = wsConn.Close()
		return err
	}
	audioSender, err := pubPC.AddTrack(audioTrack)
	if err != nil {
		_ = pubPC.Close()
		_ = wsConn.Close()
		return err
	}

	go func(sender *webrtc.RTPSender) {
		for {
			if _, _, rErr := sender.ReadRTCP(); rErr != nil {
				return
			}
		}
	}(audioSender)

	go func(sender *webrtc.RTPSender, vt *webrtc.TrackLocalStaticSample) {
		for {
			pkts, _, rErr := sender.ReadRTCP()
			if rErr != nil {
				return
			}
			needsIDR := false
			for _, pkt := range pkts {
				switch pkt.(type) {
				case *rtcp.PictureLossIndication, *rtcp.FullIntraRequest:
					needsIDR = true
				}
				if needsIDR {
					break
				}
			}
			if !needsIDR {
				continue
			}
			nowMs := time.Now().UnixMilli()
			prevMs := ss.lastPLISent.Load()
			if nowMs-prevMs < 500 || !ss.lastPLISent.CompareAndSwap(prevMs, nowMs) {
				continue
			}
			ss.mu.Lock()
			var idr []byte
			if len(ss.lastIDR) > 0 && !ss.closing {
				idr = make([]byte, len(ss.lastIDR))
				copy(idr, ss.lastIDR)
			}
			ss.mu.Unlock()
			if len(idr) == 0 {
				continue
			}
			if ss.streamMu.TryLock() {
				_ = ss.writeVideoSample(vt, idr, 0)
				ss.streamMu.Unlock()
			}
		}
	}(videoSender, videoTrack)

	answerCh := make(chan string, 1)
	iceConnectedCh := make(chan struct{})

	ss.mu.Lock()
	ss.wsMu.Lock()
	ss.wsConn = wsConn
	ss.wsMu.Unlock()
	ss.pubPC = pubPC
	ss.videoTrack = videoTrack
	ss.audioTrack = audioTrack
	ss.resetRTPClocks()
	ss.channelID = channelID
	ss.channelName = channelName
	ss.answerCh = answerCh
	ss.pendingIce = nil
	ss.remoteDescReady = false
	ss.iceConnectedCh = iceConnectedCh
	ss.iceClosedOnce = false
	ss.botSeenInRoom = false
	ss.closing = false
	ss.screenTrackRemoved = false
	ss.mu.Unlock()

	pubPC.OnICECandidate(func(c *webrtc.ICECandidate) {
		if c == nil {
			return
		}
		_ = ss.sendWSJSON(map[string]interface{}{
			"type": "voice_sfu_pub_candidate",
			"payload": map[string]interface{}{
				"channel_id": channelID,
				"candidate":  c.ToJSON(),
			},
		})
	})

	pubPC.OnICEConnectionStateChange(func(state webrtc.ICEConnectionState) {
		log.Printf("[balburdia-watch] ICE Pub state (%s): %s", channelID, state.String())
		if state == webrtc.ICEConnectionStateConnected || state == webrtc.ICEConnectionStateCompleted {
			ss.mu.Lock()
			if !ss.iceClosedOnce && ss.iceConnectedCh != nil {
				ss.iceClosedOnce = true
				close(ss.iceConnectedCh)
			}
			ss.mu.Unlock()
		}
	})

	go ss.readWSLoop(wsConn, pubPC, channelID)

	go func(conn *websocket.Conn) {
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		for range ticker.C {
			ss.wsMu.Lock()
			active := ss.wsConn == conn
			ss.wsMu.Unlock()
			if !active {
				return
			}
			_ = ss.sendWSJSON(map[string]interface{}{"type": "ping"})
		}
	}(wsConn)

	// Join target voice channel with active screen share state
	if err := ss.sendWSJSON(map[string]interface{}{
		"type": "voice_join",
		"payload": map[string]interface{}{
			"channel_id":       channelID,
			"is_muted":         false,
			"is_deafened":      true,
			"has_screen":       true,
			"has_camera":       false,
			"screen_stream_id": "screen_" + ss.botUserID,
		},
	}); err != nil {
		ss.Disconnect()
		return err
	}

	time.Sleep(150 * time.Millisecond)

	offer, err := pubPC.CreateOffer(nil)
	if err != nil {
		ss.Disconnect()
		return err
	}
	if err := pubPC.SetLocalDescription(offer); err != nil {
		ss.Disconnect()
		return err
	}

	if err := ss.sendWSJSON(map[string]interface{}{
		"type": "voice_sfu_pub_offer",
		"payload": map[string]interface{}{
			"channel_id": channelID,
			"sdp":        offer.SDP,
			"track_types": map[string]string{
				"video_screen": "screen",
				"audio_screen": "screen_audio",
			},
			"stream_types": map[string]string{
				"screen_watch": "screen",
			},
			"reset": true,
		},
	}); err != nil {
		ss.Disconnect()
		return err
	}

	var answerSDP string
	select {
	case answerSDP = <-answerCh:
	case <-time.After(10 * time.Second):
		ss.Disconnect()
		return fmt.Errorf("tempo esgotado aguardando resposta WebRTC do servidor de voz")
	}

	if err := pubPC.SetRemoteDescription(webrtc.SessionDescription{
		Type: webrtc.SDPTypeAnswer,
		SDP:  answerSDP,
	}); err != nil {
		ss.Disconnect()
		return err
	}

	ss.mu.Lock()
	ss.remoteDescReady = true
	bufferedICE := append([]webrtc.ICECandidateInit(nil), ss.pendingIce...)
	ss.pendingIce = nil
	ss.mu.Unlock()

	for _, cand := range bufferedICE {
		_ = pubPC.AddICECandidate(cand)
	}

	select {
	case <-iceConnectedCh:
	case <-time.After(10 * time.Second):
		log.Printf("[balburdia-watch] Aviso: ICE ainda conectando ao iniciar stream em %s", channelID)
	}

	ss.SendScreenShareState(channelID, true)
	// Allow SFU subscriber renegotiation to settle before pushing frame 0.
	time.Sleep(250 * time.Millisecond)
	return nil
}

func (ss *ScreenStreamer) readWSLoop(conn *websocket.Conn, pubPC *webrtc.PeerConnection, expectedChanID string) {
	defer func() {
		ss.wsMu.Lock()
		if ss.wsConn == conn {
			ss.wsConn = nil
		}
		ss.wsMu.Unlock()
	}()
	for {
		_, msgBytes, err := conn.ReadMessage()
		if err != nil {
			return
		}
		var env struct {
			Type      string          `json:"type"`
			ChannelID string          `json:"channel_id"`
			Payload   json.RawMessage `json:"payload"`
		}
		if json.Unmarshal(msgBytes, &env) != nil {
			continue
		}

		switch env.Type {
		case "voice_sfu_pub_answer":
			if env.ChannelID != "" && env.ChannelID != expectedChanID {
				continue
			}
			var p struct {
				SDP string `json:"sdp"`
			}
			if json.Unmarshal(env.Payload, &p) == nil && p.SDP != "" {
				ss.mu.Lock()
				ch := ss.answerCh
				ss.mu.Unlock()
				if ch != nil {
					select {
					case ch <- p.SDP:
					default:
					}
				}
			}

		case "voice_sfu_pub_candidate":
			if env.ChannelID != "" && env.ChannelID != expectedChanID {
				continue
			}
			var p struct {
				Candidate webrtc.ICECandidateInit `json:"candidate"`
			}
			if json.Unmarshal(env.Payload, &p) == nil && p.Candidate.Candidate != "" {
				ss.mu.Lock()
				ready := ss.remoteDescReady && ss.pubPC == pubPC
				if !ready && ss.pubPC == pubPC {
					ss.pendingIce = append(ss.pendingIce, p.Candidate)
				}
				ss.mu.Unlock()
				if ready {
					_ = pubPC.AddICECandidate(p.Candidate)
				}
			}

		case "voice_state_sync", "voice_rooms_state":
			var p struct {
				Rooms map[string][]struct {
					UserID string `json:"user_id"`
				} `json:"rooms"`
			}
			if json.Unmarshal(env.Payload, &p) == nil {
				members := p.Rooms[expectedChanID]
				botPresent := false
				humanCount := 0
				for _, m := range members {
					if m.UserID == ss.botUserID {
						botPresent = true
					} else if m.UserID != "" {
						humanCount++
					}
				}
				ss.mu.Lock()
				if botPresent {
					ss.botSeenInRoom = true
				}
				seen := ss.botSeenInRoom
				isClosing := ss.closing
				ss.mu.Unlock()

				if seen && !isClosing {
					if ss.onRoomOccupancyChange != nil {
						go ss.onRoomOccupancyChange(botPresent, humanCount)
					}
					if !botPresent {
						return
					}
				}
			}
		}
	}
}

// BeginPlaybackEpoch advances the playback/pause generation token so stale pause requests exit without acting.
func (ss *ScreenStreamer) BeginPlaybackEpoch() int64 {
	return ss.pauseGen.Add(1)
}

// ClearLastIDR clears any cached keyframe so a new track or resolution cannot replay an old frame.
func (ss *ScreenStreamer) ClearLastIDR() {
	ss.mu.Lock()
	ss.lastIDR = nil
	ss.mu.Unlock()
}

// StopPauseLoop stops any active paused frozen-frame and silence refresher and waits for exit.
func (ss *ScreenStreamer) StopPauseLoop() {
	ss.mu.Lock()
	cancel := ss.pauseCancel
	done := ss.pauseDone
	ss.pauseCancel = nil
	ss.pauseDone = nil
	ss.mu.Unlock()
	if cancel != nil {
		cancel()
	}
	if done != nil {
		<-done
	}
}

// StartPauseLoop repeats the last IDR keyframe at 1 FPS and sends 20ms Opus silence frames while paused.
func (ss *ScreenStreamer) StartPauseLoop() {
	ss.StartPauseLoopForEpoch(ss.pauseGen.Load())
}

// StartPauseLoopForEpoch starts the paused frozen-frame/silence refresher only if epoch matches the current playback generation.
func (ss *ScreenStreamer) StartPauseLoopForEpoch(epoch int64) {
	if ss.pauseGen.Load() != epoch {
		return
	}
	ss.StopPauseLoop()
	if ss.pauseGen.Load() != epoch {
		return
	}
	ss.mu.Lock()
	if len(ss.lastIDR) == 0 || ss.videoTrack == nil || ss.closing || ss.pauseGen.Load() != epoch {
		ss.mu.Unlock()
		return
	}
	idr := make([]byte, len(ss.lastIDR))
	copy(idr, ss.lastIDR)
	vt := ss.videoTrack
	at := ss.audioTrack
	pCtx, pCancel := context.WithCancel(context.Background())
	pDone := make(chan struct{})
	ss.pauseCancel = pCancel
	ss.pauseDone = pDone
	ss.mu.Unlock()

	go func() {
		defer close(pDone)
		var wallBase time.Time
		ss.runSyncedKeepaliveLoop(
			pCtx,
			vt,
			at,
			idr,
			pauseVideoKeepaliveInterval,
			&wallBase,
			func() bool { return ss.pauseGen.Load() == epoch },
			true,
		)
	}()
}

func (ss *ScreenStreamer) Disconnect() {
	ss.StopPauseLoop()
	ss.mu.Lock()
	ss.closing = true
	chanID := ss.channelID
	pubPC := ss.pubPC
	ss.channelID = ""
	ss.channelName = ""
	ss.pubPC = nil
	ss.videoTrack = nil
	ss.audioTrack = nil
	ss.resetRTPClocks()
	ss.answerCh = nil
	ss.remoteDescReady = false
	ss.pendingIce = nil
	ss.botSeenInRoom = false
	ss.lastIDR = nil
	ss.mu.Unlock()

	if chanID != "" {
		ss.SendScreenShareState(chanID, false)
		_ = ss.sendWSJSON(map[string]interface{}{
			"type": "voice_leave",
			"payload": map[string]interface{}{
				"channel_id": chanID,
			},
		})
	}

	ss.wsMu.Lock()
	conn := ss.wsConn
	ss.wsConn = nil
	ss.wsMu.Unlock()

	if pubPC != nil {
		_ = pubPC.Close()
	}
	if conn != nil {
		_ = conn.Close()
	}
}

func findFFmpegBinary() string {
	if p, err := exec.LookPath("ffmpeg"); err == nil {
		return p
	}
	if runtime.GOOS == "windows" {
		for _, cand := range []string{
			`C:\ffmpeg\bin\ffmpeg.exe`,
			`C:\Program Files\ffmpeg\bin\ffmpeg.exe`,
		} {
			if _, err := exec.LookPath(cand); err == nil {
				return cand
			}
		}
	}
	return ""
}

// findAnnexBStartCode finds the index and byte length (3 or 4) of the next Annex-B start code.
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

// isH264IDR returns true if the Annex-B access unit contains an H.264 IDR keyframe NAL (type 5).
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

// splitH264AccessUnits reads an Annex-B byte stream and calls onAU for each complete picture Access Unit.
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

// startLocalStreamAuthProxy creates a private 127.0.0.1 HTTP relay for FFmpeg so
// Jellyfin auth headers and upstream URLs never appear on the ffmpeg process command line.
func startLocalStreamAuthProxy(
	parentCtx context.Context,
	streamURL, apiKey, deviceID string,
) (proxyURL string, closeFn func(), err error) {
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		return "", nil, err
	}

	secretPath := "/stream/" + newRandomHex(16)
	authHeader := buildJellyfinAuthHeader(apiKey, deviceID)
	cleanKey := strings.TrimSpace(apiKey)

	client := &http.Client{
		Transport: &http.Transport{
			DialContext: (&net.Dialer{
				Timeout: 15 * time.Second,
			}).DialContext,
			ResponseHeaderTimeout: 40 * time.Second,
		},
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		if subtle.ConstantTimeCompare([]byte(r.URL.Path), []byte(secretPath)) != 1 {
			http.NotFound(w, r)
			return
		}

		reqCtx, cancel := context.WithCancel(r.Context())
		defer cancel()

		doneCh := make(chan struct{})
		defer close(doneCh)
		go func() {
			select {
			case <-parentCtx.Done():
				cancel()
			case <-doneCh:
			}
		}()

		upReq, reqErr := http.NewRequestWithContext(reqCtx, r.Method, streamURL, nil)
		if reqErr != nil {
			http.Error(w, "invalid stream target", http.StatusBadGateway)
			return
		}
		upReq.Header.Set("Authorization", authHeader)
		upReq.Header.Set("X-MediaBrowser-Token", cleanKey)
		upReq.Header.Set("X-Emby-Token", cleanKey)
		upReq.Header.Set("Cache-Control", "no-cache")
		if rng := r.Header.Get("Range"); rng != "" {
			upReq.Header.Set("Range", rng)
		}

		resp, doErr := client.Do(upReq)
		if doErr != nil {
			http.Error(w, "upstream stream error", http.StatusBadGateway)
			return
		}
		defer resp.Body.Close()

		for _, hdr := range []string{"Content-Type", "Content-Length", "Accept-Ranges", "Content-Range"} {
			if val := resp.Header.Get(hdr); val != "" {
				w.Header().Set(hdr, val)
			}
		}
		w.WriteHeader(resp.StatusCode)
		if r.Method == http.MethodGet {
			_, _ = io.Copy(w, resp.Body)
		}
	})

	srv := &http.Server{
		Handler:           mux,
		ReadHeaderTimeout: 10 * time.Second,
	}

	var closeOnce sync.Once
	closeFn = func() {
		closeOnce.Do(func() {
			_ = srv.Close()
			_ = ln.Close()
		})
	}

	go func() {
		_ = srv.Serve(ln)
	}()

	return fmt.Sprintf("http://%s%s", ln.Addr().String(), secretPath), closeFn, nil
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

var (
	ffmpegSubFilterCacheMu sync.Mutex
	ffmpegSubFilterCache   = map[string]bool{}
)

func ffmpegSupportsSubtitlesFilter(ffmpegPath string) bool {
	if strings.TrimSpace(ffmpegPath) == "" {
		return false
	}
	ffmpegSubFilterCacheMu.Lock()
	if cached, ok := ffmpegSubFilterCache[ffmpegPath]; ok {
		ffmpegSubFilterCacheMu.Unlock()
		return cached
	}
	ffmpegSubFilterCacheMu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, ffmpegPath, "-hide_banner", "-filters").CombinedOutput()
	supported := false
	if err == nil || len(out) > 0 {
		for _, line := range strings.Split(string(out), "\n") {
			if strings.Contains(line, " subtitles ") {
				supported = true
				break
			}
		}
	}

	ffmpegSubFilterCacheMu.Lock()
	ffmpegSubFilterCache[ffmpegPath] = supported
	ffmpegSubFilterCacheMu.Unlock()
	return supported
}

func escapeFFmpegFilterPath(p string) string {
	slashed := filepath.ToSlash(p)
	var b strings.Builder
	b.Grow(len(slashed) + 8)
	b.WriteByte('\'')
	for i := 0; i < len(slashed); i++ {
		ch := slashed[i]
		switch ch {
		case ':':
			b.WriteString(`\:`)
		case '\'':
			b.WriteString(`'\\\''`)
		case '\\':
			b.WriteString(`\\`)
		default:
			b.WriteByte(ch)
		}
	}
	b.WriteByte('\'')
	return b.String()
}

func buildIngestFFmpegArgs(localStreamURL, videoTCPURL, audioTCPURL string, maxHeight, videoBitrate, fps int) []string {
	return buildIngestFFmpegArgsWithEncoder(localStreamURL, videoTCPURL, audioTCPURL, maxHeight, videoBitrate, fps, "", "cpu")
}

func buildIngestFFmpegArgsWithSubtitle(localStreamURL, videoTCPURL, audioTCPURL string, maxHeight, videoBitrate, fps int, localSubtitlePath string) []string {
	return buildIngestFFmpegArgsWithEncoder(localStreamURL, videoTCPURL, audioTCPURL, maxHeight, videoBitrate, fps, localSubtitlePath, "cpu")
}

func buildIngestFFmpegArgsWithEncoder(localStreamURL, videoTCPURL, audioTCPURL string, maxHeight, videoBitrate, fps int, localSubtitlePath, encoder string) []string {
	if fps != 30 {
		fps = 24
	}
	gop := fps
	level := h264LevelForHeight(maxHeight)
	bitrateStr := strconv.Itoa(videoBitrate)
	bufSize := videoBitrate
	if videoBitrate >= 10000000 {
		bufSize = videoBitrate * 2
	}
	bufSizeStr := strconv.Itoa(bufSize)
	enc := normalizeVideoEncoder(encoder)
	if enc == "auto" {
		enc = "cpu"
	}
	vf := fmt.Sprintf("scale=-2:'min(%d,ih)'", maxHeight)
	if cleanSub := strings.TrimSpace(localSubtitlePath); cleanSub != "" {
		vf = fmt.Sprintf("scale=-2:'min(%d,ih)',subtitles=filename=%s", maxHeight, escapeFFmpegFilterPath(cleanSub))
	}
	af := "aresample=async=1000:first_pts=0"

	args := []string{
		"-hide_banner",
		"-loglevel", "error",
		"-fflags", "+genpts",
		"-probesize", "2097152",
		"-analyzeduration", "4000000",
		"-thread_queue_size", "1024",
		"-reconnect", "1",
		"-reconnect_streamed", "1",
		"-reconnect_delay_max", "5",
	}
	if enc == "vaapi" {
		vaapiDevice := strings.TrimSpace(os.Getenv("BALBURDIA_VAAPI_DEVICE"))
		if vaapiDevice == "" {
			vaapiDevice = "/dev/dri/renderD128"
		}
		args = append(args, "-vaapi_device", vaapiDevice)
	}
	args = append(args, "-i", localStreamURL)

	switch enc {
	case "nvenc":
		args = append(args,
			"-map", "0:v:0",
			"-vf", vf,
			"-c:v", "h264_nvenc",
			"-preset", "fast",
			"-rc", "cbr",
			"-zerolatency", "1",
			"-bf", "0",
			"-forced-idr", "1",
			"-profile:v", "baseline",
			"-level", level,
			"-pix_fmt", "yuv420p",
			"-g", strconv.Itoa(gop),
			"-keyint_min", strconv.Itoa(gop),
			"-b:v", bitrateStr,
			"-maxrate", bitrateStr,
			"-bufsize", bufSizeStr,
			"-vsync", "cfr",
			"-r", strconv.Itoa(fps),
			"-avoid_negative_ts", "make_zero",
			"-max_muxing_queue_size", "1024",
			"-bsf:v", "dump_extra=freq=keyframe",
			"-f", "h264",
			videoTCPURL,
		)
	case "vaapi":
		args = append(args,
			"-map", "0:v:0",
			"-vf", vf+",format=nv12,hwupload",
			"-c:v", "h264_vaapi",
			"-bf", "0",
			"-profile:v", "constrained_baseline",
			"-level", level,
			"-g", strconv.Itoa(gop),
			"-b:v", bitrateStr,
			"-maxrate", bitrateStr,
			"-bufsize", bufSizeStr,
			"-vsync", "cfr",
			"-r", strconv.Itoa(fps),
			"-avoid_negative_ts", "make_zero",
			"-max_muxing_queue_size", "1024",
			"-bsf:v", "dump_extra=freq=keyframe",
			"-f", "h264",
			videoTCPURL,
		)
	case "qsv":
		args = append(args,
			"-map", "0:v:0",
			"-vf", vf,
			"-c:v", "h264_qsv",
			"-preset", "veryfast",
			"-bf", "0",
			"-profile:v", "baseline",
			"-level", level,
			"-g", strconv.Itoa(gop),
			"-b:v", bitrateStr,
			"-maxrate", bitrateStr,
			"-bufsize", bufSizeStr,
			"-vsync", "cfr",
			"-r", strconv.Itoa(fps),
			"-avoid_negative_ts", "make_zero",
			"-max_muxing_queue_size", "1024",
			"-bsf:v", "dump_extra=freq=keyframe",
			"-f", "h264",
			videoTCPURL,
		)
	default:
		args = append(args,
			"-map", "0:v:0",
			"-vf", vf,
			"-c:v", "libx264",
			"-preset", "ultrafast",
			"-tune", "zerolatency",
			"-profile:v", "baseline",
			"-level", level,
			"-pix_fmt", "yuv420p",
			"-slices", "1",
			"-g", strconv.Itoa(gop),
			"-keyint_min", strconv.Itoa(gop),
			"-sc_threshold", "0",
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
		)
	}

	args = append(args,
		"-map", "0:a:0?",
		"-af", af,
		"-ac", "2",
		"-ar", "48000",
		"-f", "s16le",
		audioTCPURL,
	)
	return args
}

// StreamAV launches a single synchronized FFmpeg transcode/ingest reader from Jellyfin and feeds
// H.264 video frames + real-time gain-adjusted Opus audio frames into WebRTC.
func (ss *ScreenStreamer) StreamAV(
	ctx context.Context,
	streamURL, apiKey, deviceID, quality string,
	fps, startSec int,
	onFirstFrame func(),
	onProgressSec func(sec int),
) (finishedNormally bool, err error) {
	return ss.StreamAVWithSubtitle(ctx, streamURL, apiKey, deviceID, quality, fps, startSec, "", onFirstFrame, onProgressSec)
}

// StreamAVWithSubtitle launches FFmpeg with an optional pre-shifted local subtitle file
// rendered via libass so Jellyfin never has to burn in subtitles during a StartTimeTicks seek.
func (ss *ScreenStreamer) StreamAVWithSubtitle(
	ctx context.Context,
	streamURL, apiKey, deviceID, quality string,
	fps, startSec int,
	localSubtitlePath string,
	onFirstFrame func(),
	onProgressSec func(sec int),
) (finishedNormally bool, err error) {
	ss.BeginPlaybackEpoch()
	ss.StopPauseLoop()
	ss.streamMu.Lock()
	defer ss.streamMu.Unlock()

	if ctx.Err() != nil {
		return false, nil
	}

	streamCtx, streamCancel := context.WithCancel(ctx)
	defer streamCancel()

	ss.mu.Lock()
	videoTrack := ss.videoTrack
	audioTrack := ss.audioTrack
	var cachedIDR []byte
	if len(ss.lastIDR) > 0 {
		cachedIDR = make([]byte, len(ss.lastIDR))
		copy(cachedIDR, ss.lastIDR)
	}
	ss.mu.Unlock()
	if videoTrack == nil || audioTrack == nil {
		return false, fmt.Errorf("tracks WebRTC de tela nao inicializadas")
	}

	// Keep both WebRTC RTP clocks locked together while Jellyfin seeks/opens a stream.
	// Skip keepalive on brand new connections without a cached IDR so audio never runs ahead of video.
	keepaliveWallBase, stopSeekKeepalive := ss.startSeekKeepalive(streamCtx, videoTrack, audioTrack, cachedIDR)
	defer stopSeekKeepalive()

	ffmpegPath := findFFmpegBinary()
	if ffmpegPath == "" {
		return false, fmt.Errorf("ffmpeg nao encontrado no servidor")
	}

	effectiveEncoder := resolveEffectiveVideoEncoder(ffmpegPath, ss.VideoEncoder())
	finishedNormally, producedFrame, err := ss.streamAVAttempt(
		streamCtx,
		ffmpegPath,
		videoTrack,
		audioTrack,
		cachedIDR,
		keepaliveWallBase,
		stopSeekKeepalive,
		streamURL,
		apiKey,
		deviceID,
		quality,
		fps,
		startSec,
		localSubtitlePath,
		effectiveEncoder,
		onFirstFrame,
		onProgressSec,
	)
	if effectiveEncoder != "cpu" && err != nil && !producedFrame && ctx.Err() == nil {
		log.Printf("[balburdia-watch] [stream] Aviso: encoder de hardware (%s) falhou antes do primeiro quadro (%v); fazendo fallback automatico para CPU (libx264)", effectiveEncoder, err)
		finishedNormally, _, err = ss.streamAVAttempt(
			streamCtx,
			ffmpegPath,
			videoTrack,
			audioTrack,
			cachedIDR,
			keepaliveWallBase,
			stopSeekKeepalive,
			streamURL,
			apiKey,
			deviceID,
			quality,
			fps,
			startSec,
			localSubtitlePath,
			"cpu",
			onFirstFrame,
			onProgressSec,
		)
	}
	return finishedNormally, err
}

func (ss *ScreenStreamer) streamAVAttempt(
	parentCtx context.Context,
	ffmpegPath string,
	videoTrack, audioTrack *webrtc.TrackLocalStaticSample,
	cachedIDR []byte,
	keepaliveWallBase *time.Time,
	stopSeekKeepalive func(),
	streamURL, apiKey, deviceID, quality string,
	fps, startSec int,
	localSubtitlePath string,
	effectiveEncoder string,
	onFirstFrame func(),
	onProgressSec func(sec int),
) (finishedNormally bool, producedFrame bool, err error) {
	streamCtx, streamCancel := context.WithCancel(parentCtx)
	defer streamCancel()

	_, prof := resolveQualityProfile(quality)
	if fps != 30 {
		fps = 24
	}
	frameDur := time.Second / time.Duration(fps)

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

	localStreamURL, closeProxy, err := startLocalStreamAuthProxy(streamCtx, streamURL, apiKey, deviceID)
	if err != nil {
		return false, false, fmt.Errorf("falha ao iniciar proxy local de stream: %w", err)
	}
	defer closeProxy()

	ingestArgs := buildIngestFFmpegArgsWithEncoder(localStreamURL, videoTCPURL, audioTCPURL, prof.MaxHeight, prof.VideoBitrate, fps, localSubtitlePath, effectiveEncoder)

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
	var opusStderr bytes.Buffer
	cmdOpus.Stderr = &opusStderr

	if err := cmdOpus.Start(); err != nil {
		return false, false, fmt.Errorf("falha ao iniciar encoder opus ffmpeg: %w", err)
	}
	if err := cmdIngest.Start(); err != nil {
		if cmdOpus.Process != nil {
			_ = cmdOpus.Process.Kill()
		}
		_ = cmdOpus.Wait()
		return false, false, fmt.Errorf("falha ao iniciar stream ffmpeg: %w", err)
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
	openTimer := time.NewTimer(45 * time.Second)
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
				return false, false, fmt.Errorf("timeout ao abrir video do Jellyfin: %s", errMsg)
			}
			return false, false, fmt.Errorf("timeout ao abrir video do Jellyfin")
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
			log.Printf("[balburdia-watch] [stream] Aviso: stream sem conexao de audio apos 5s")
		}
	}
	if audioConn != nil {
		defer audioConn.Close()
	}

	var firstFrameOnce sync.Once
	markFirstFrame := func() {
		firstFrameOnce.Do(func() {
			if onFirstFrame != nil {
				onFirstFrame()
			}
		})
	}

	videoReadyCh := make(chan struct{})
	var videoReadyOnce sync.Once
	audioReadyCh := make(chan struct{})
	var audioReadyOnce sync.Once
	clockReadyCh := make(chan struct{})
	var clockOnce sync.Once
	syncClock := newAVSyncClock(audioConn != nil)
	var baseClock time.Time
	setBaseClock := func(fallbackIDR []byte) time.Time {
		clockOnce.Do(func() {
			stopSeekKeepalive()
			bridgeIDR := cachedIDR
			if len(bridgeIDR) == 0 {
				bridgeIDR = fallbackIDR
			}
			ss.reconcileRTPClocks(streamCtx, videoTrack, audioTrack, bridgeIDR, *keepaliveWallBase)
			baseClock = syncClock.StartAt(time.Now())
			close(clockReadyCh)
		})
		return baseClock
	}

	var wg sync.WaitGroup

	// 1. Audio PCM gain pump + Ogg Opus 1.0x wall-clock WebRTC sender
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
					vol := ss.volumePercent.Load()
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
			audioClockWaited := false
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
					if !audioClockWaited {
						audioClockWaited = true
						audioReadyOnce.Do(func() { close(audioReadyCh) })
						select {
						case <-clockReadyCh:
						case <-time.After(5 * time.Second):
							setBaseClock(nil)
							log.Printf("[balburdia-watch] [stream] Aviso: audio iniciou antes do primeiro quadro de video (aguardando video)")
							wg.Add(1)
							go func() {
								defer wg.Done()
								select {
								case <-videoReadyCh:
								case <-streamCtx.Done():
								case <-time.After(10 * time.Second):
									if streamCtx.Err() == nil {
										errDetail := strings.TrimSpace(ingestStderr.String())
										if errDetail != "" {
											log.Printf("[balburdia-watch] [stream] Aviso: video sem primeiro quadro 10s apos audio (%s)", errDetail)
										} else {
											log.Printf("[balburdia-watch] [stream] Aviso: video sem primeiro quadro 10s apos audio")
										}
									}
								}
							}()
						case <-streamCtx.Done():
							return
						}
					}
					if lateBy := time.Since(baseClock); lateBy > 40*time.Millisecond && audioMediaPos+sampleDur <= lateBy {
						silenceSteps := int(sampleDur / opusFrameDuration)
						if silenceSteps < 1 {
							silenceSteps = 1
						}
						for i := 0; i < silenceSteps; i++ {
							if wErr := ss.writeAudioSample(audioTrack, opusSilenceFrame, opusFrameDuration); wErr != nil {
								return
							}
						}
						audioMediaPos += time.Duration(silenceSteps) * opusFrameDuration
						continue
					}
					_ = syncClock.TargetAt(time.Now(), audioMediaPos, false)
					audioClockStarted = true
				} else {
					target := syncClock.TargetAt(time.Now(), audioMediaPos, false)
					if !sleepUntilCtx(streamCtx, target) {
						return
					}
				}

				if wErr := ss.writeAudioSample(audioTrack, pageData, sampleDur); wErr != nil {
					return
				}
				audioMediaPos += sampleDur
			}
		}()
	} else {
		syncClock.DisableAudio()
		audioReadyOnce.Do(func() { close(audioReadyCh) })
		_ = opusStdin.Close()
	}

	// 2. H.264 Annex-B Access Unit 1.0x wall-clock WebRTC sender + IDR capture + progress tracking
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
			ss.mu.Lock()
			ss.lastIDR = idrCopy
			ss.mu.Unlock()
		}

		videoMediaPos := time.Duration(frameCount) * frameDur
		if !videoClockStarted {
			videoReadyOnce.Do(func() { close(videoReadyCh) })
			if audioConn != nil {
				select {
				case <-audioReadyCh:
				case <-time.After(5 * time.Second):
				case <-streamCtx.Done():
					return streamCtx.Err()
				}
			}
			setBaseClock(au)
			_ = syncClock.TargetAt(time.Now(), 0, true)
			videoClockStarted = true
		} else {
			target := syncClock.TargetAt(time.Now(), videoMediaPos, true)
			if !sleepUntilCtx(streamCtx, target) {
				return streamCtx.Err()
			}
		}

		if wErr := ss.writeVideoSample(videoTrack, au, frameDur); wErr != nil {
			return wErr
		}
		markFirstFrame()
		frameCount++
		curSec := startSec + int(frameCount/int64(fps))
		if curSec != lastReportedSec {
			lastReportedSec = curSec
			if onProgressSec != nil {
				onProgressSec(curSec)
			}
		}
		return nil
	})

	streamCancel()
	_ = audioConn
	wg.Wait()

	if parentCtx.Err() != nil {
		return false, frameCount > 0, nil
	}
	if videoErr != nil && videoErr != io.EOF {
		errTxt := strings.TrimSpace(ingestStderr.String())
		if errTxt != "" {
			return false, frameCount > 0, fmt.Errorf("erro no stream de video (%v): %s", videoErr, errTxt)
		}
		return false, frameCount > 0, videoErr
	}
	if frameCount == 0 {
		errTxt := strings.TrimSpace(ingestStderr.String())
		if errTxt != "" {
			return false, false, fmt.Errorf("stream sem quadros de video: %s", errTxt)
		}
		return false, false, fmt.Errorf("stream encerrado sem quadros de video")
	}

	return true, true, nil
}

