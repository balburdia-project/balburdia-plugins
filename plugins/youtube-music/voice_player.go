package main

import (
	"bytes"
	"context"
	"crypto/tls"
	"encoding/binary"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math"
	"net/url"
	"os"
	"os/exec"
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

type VoicePlayer struct {
	mu                    sync.Mutex
	wsMu                  sync.Mutex
	streamMu              sync.Mutex
	renegMu               sync.Mutex
	apiURL                string
	botToken              string
	botUserID             string
	cookiesPathFn         func() string
	ytdlpPathFn           func() string
	onRoomOccupancyChange func(botPresent bool, humanCount int)

	wsConn              *websocket.Conn
	pubPC               *webrtc.PeerConnection
	audioTrack          *webrtc.TrackLocalStaticSample
	videoTrack          *webrtc.TrackLocalStaticSample
	videoSender         *webrtc.RTPSender
	videoTrackID        string
	videoActive         bool
	videoTrackSeq       atomic.Int64
	lastIDR             []byte
	pauseCancel         context.CancelFunc
	pauseDone           chan struct{}
	pauseGen            atomic.Int64
	lastPLISent         atomic.Int64
	channelID           string
	channelName         string
	answerCh            chan string
	pendingIce          []webrtc.ICECandidateInit
	remoteDescReady     bool
	iceConnectedCh      chan struct{}
	iceClosedOnce       bool
	botSeenInRoom       bool
	closing             bool
	volumePercent        atomic.Int32
	cachedTrackURL       string
	cachedAudioLang      string
	cachedAudioURL       string
	cachedAudioExp       time.Time
	cachedVideoTrackURL  string
	cachedVideoQuality   string
	cachedVideoAudioLang string
	cachedVideoURL       string
	cachedVideoAudioURL  string
	cachedVideoExp       time.Time
	directAudioURLs      map[string]bool
}

func newVoicePlayer(
	apiURL, botToken, botUserID string,
	cookiesPathFn func() string,
	ytdlpPathFn func() string,
	onRoomOccupancyChange func(botPresent bool, humanCount int),
) *VoicePlayer {
	vp := &VoicePlayer{
		apiURL:                strings.TrimRight(apiURL, "/"),
		botToken:              botToken,
		botUserID:             botUserID,
		cookiesPathFn:         cookiesPathFn,
		ytdlpPathFn:           ytdlpPathFn,
		onRoomOccupancyChange: onRoomOccupancyChange,
		directAudioURLs:       make(map[string]bool),
	}
	vp.volumePercent.Store(70)
	return vp
}

func (vp *VoicePlayer) SetVolume(vol int) {
	if vol < 10 {
		vol = 10
	}
	if vol > 150 {
		vol = 150
	}
	vp.volumePercent.Store(int32(vol))
}

func (vp *VoicePlayer) buildWSURL() string {
	wsBase := vp.apiURL
	if strings.HasPrefix(wsBase, "https://") {
		wsBase = "wss://" + strings.TrimPrefix(wsBase, "https://")
	} else if strings.HasPrefix(wsBase, "http://") {
		wsBase = "ws://" + strings.TrimPrefix(wsBase, "http://")
	}
	return fmt.Sprintf("%s/ws?token=%s", wsBase, url.QueryEscape(vp.botToken))
}

func (vp *VoicePlayer) sendWSJSON(v interface{}) error {
	data, err := json.Marshal(v)
	if err != nil {
		return err
	}
	vp.wsMu.Lock()
	conn := vp.wsConn
	if conn == nil {
		vp.wsMu.Unlock()
		return fmt.Errorf("websocket nao conectado")
	}
	err = conn.WriteMessage(websocket.TextMessage, data)
	vp.wsMu.Unlock()
	return err
}

func (vp *VoicePlayer) ConnectedChannel() (string, string) {
	vp.mu.Lock()
	defer vp.mu.Unlock()
	return vp.channelID, vp.channelName
}

func (vp *VoicePlayer) EnsureConnected(channelID, channelName string) error {
	if strings.TrimSpace(channelID) == "" {
		return fmt.Errorf("canal de voz invalido")
	}

	vp.mu.Lock()
	alreadySame := vp.channelID == channelID &&
		vp.wsConn != nil &&
		vp.pubPC != nil &&
		vp.audioTrack != nil &&
		vp.pubPC.ConnectionState() != webrtc.PeerConnectionStateClosed &&
		vp.pubPC.ConnectionState() != webrtc.PeerConnectionStateFailed
	if alreadySame {
		vp.mu.Unlock()
		return nil
	}
	vp.mu.Unlock()

	vp.Disconnect()

	dialer := websocket.Dialer{
		HandshakeTimeout: 8 * time.Second,
		TLSClientConfig: &tls.Config{
			InsecureSkipVerify: strings.HasPrefix(vp.apiURL, "https://127.0.0.1") || strings.HasPrefix(vp.apiURL, "https://localhost"),
		},
	}
	wsConn, resp, err := dialer.Dial(vp.buildWSURL(), nil)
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

	audioTrack, err := webrtc.NewTrackLocalStaticSample(
		webrtc.RTPCodecCapability{
			MimeType:  webrtc.MimeTypeOpus,
			ClockRate: 48000,
			Channels:  2,
		},
		"audio_music",
		"stream_music",
	)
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

	answerCh := make(chan string, 1)
	iceConnectedCh := make(chan struct{})

	vp.mu.Lock()
	vp.wsMu.Lock()
	vp.wsConn = wsConn
	vp.wsMu.Unlock()
	vp.pubPC = pubPC
	vp.audioTrack = audioTrack
	vp.videoTrack = nil
	vp.videoSender = nil
	vp.videoTrackID = ""
	vp.videoActive = false
	vp.lastIDR = nil
	vp.channelID = channelID
	vp.channelName = channelName
	vp.answerCh = answerCh
	vp.pendingIce = nil
	vp.remoteDescReady = false
	vp.iceConnectedCh = iceConnectedCh
	vp.iceClosedOnce = false
	vp.botSeenInRoom = false
	vp.closing = false
	vp.mu.Unlock()

	pubPC.OnICECandidate(func(c *webrtc.ICECandidate) {
		if c == nil {
			return
		}
		_ = vp.sendWSJSON(map[string]interface{}{
			"type": "voice_sfu_pub_candidate",
			"payload": map[string]interface{}{
				"channel_id": channelID,
				"candidate":  c.ToJSON(),
			},
		})
	})

	pubPC.OnICEConnectionStateChange(func(state webrtc.ICEConnectionState) {
		log.Printf("[youtube-music] ICE Pub state (%s): %s", channelID, state.String())
		if state == webrtc.ICEConnectionStateConnected || state == webrtc.ICEConnectionStateCompleted {
			vp.mu.Lock()
			if !vp.iceClosedOnce && vp.iceConnectedCh != nil {
				vp.iceClosedOnce = true
				close(vp.iceConnectedCh)
			}
			vp.mu.Unlock()
		}
	})

	go vp.readWSLoop(wsConn, pubPC, channelID)

	// Ping keepalive so server WS never idles out
	go func(conn *websocket.Conn) {
		ticker := time.NewTicker(15 * time.Second)
		defer ticker.Stop()
		for range ticker.C {
			vp.wsMu.Lock()
			active := vp.wsConn == conn
			vp.wsMu.Unlock()
			if !active {
				return
			}
			_ = vp.sendWSJSON(map[string]interface{}{"type": "ping"})
		}
	}(wsConn)

	// 1. Join the target voice channel
	if err := vp.sendWSJSON(map[string]interface{}{
		"type": "voice_join",
		"payload": map[string]interface{}{
			"channel_id":  channelID,
			"is_muted":    false,
			"is_deafened": true,
			"has_screen":  false,
			"has_camera":  false,
		},
	}); err != nil {
		vp.Disconnect()
		return err
	}

	time.Sleep(150 * time.Millisecond)

	// 2. Publish Opus track offer to SFU
	offer, err := pubPC.CreateOffer(nil)
	if err != nil {
		vp.Disconnect()
		return err
	}
	if err := pubPC.SetLocalDescription(offer); err != nil {
		vp.Disconnect()
		return err
	}

	if err := vp.sendWSJSON(map[string]interface{}{
		"type": "voice_sfu_pub_offer",
		"payload": map[string]interface{}{
			"channel_id": channelID,
			"sdp":        offer.SDP,
			"track_types": map[string]string{
				"audio_music": "mic",
			},
			"stream_types": map[string]string{
				"stream_music": "user",
			},
			"reset": true,
		},
	}); err != nil {
		vp.Disconnect()
		return err
	}

	var answerSDP string
	select {
	case answerSDP = <-answerCh:
	case <-time.After(10 * time.Second):
		vp.Disconnect()
		return fmt.Errorf("tempo esgotado aguardando resposta WebRTC do servidor de voz")
	}

	if err := pubPC.SetRemoteDescription(webrtc.SessionDescription{
		Type: webrtc.SDPTypeAnswer,
		SDP:  answerSDP,
	}); err != nil {
		vp.Disconnect()
		return err
	}

	vp.mu.Lock()
	vp.remoteDescReady = true
	bufferedICE := append([]webrtc.ICECandidateInit(nil), vp.pendingIce...)
	vp.pendingIce = nil
	vp.mu.Unlock()

	for _, cand := range bufferedICE {
		_ = pubPC.AddICECandidate(cand)
	}

	select {
	case <-iceConnectedCh:
	case <-time.After(10 * time.Second):
		log.Printf("[youtube-music] Aviso: ICE ainda conectando ao iniciar stream em %s", channelID)
	}

	return nil
}

func (vp *VoicePlayer) readWSLoop(conn *websocket.Conn, pubPC *webrtc.PeerConnection, expectedChanID string) {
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
				vp.mu.Lock()
				ch := vp.answerCh
				vp.mu.Unlock()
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
				vp.mu.Lock()
				ready := vp.remoteDescReady && vp.pubPC == pubPC
				if !ready && vp.pubPC == pubPC {
					vp.pendingIce = append(vp.pendingIce, p.Candidate)
				}
				vp.mu.Unlock()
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
					if m.UserID == vp.botUserID {
						botPresent = true
					} else if m.UserID != "" {
						humanCount++
					}
				}
				vp.mu.Lock()
				if botPresent {
					vp.botSeenInRoom = true
				}
				seen := vp.botSeenInRoom
				isClosing := vp.closing
				vp.mu.Unlock()

				if seen && !isClosing {
					if vp.onRoomOccupancyChange != nil {
						go vp.onRoomOccupancyChange(botPresent, humanCount)
					}
					if !botPresent {
						return
					}
				}
			}
		}
	}
}

func (vp *VoicePlayer) SendSpeaking(speaking bool) {
	_ = vp.sendWSJSON(map[string]interface{}{
		"type": "voice_speaking",
		"payload": map[string]interface{}{
			"is_speaking": speaking,
		},
	})
}

func (vp *VoicePlayer) SendScreenShareState(channelID string, sharing bool) {
	if strings.TrimSpace(channelID) == "" {
		return
	}
	payload := map[string]interface{}{
		"channel_id":  channelID,
		"is_muted":    false,
		"is_deafened": true,
		"has_screen":  sharing,
		"has_camera":  false,
	}
	if sharing && vp.botUserID != "" {
		payload["screen_stream_id"] = "screen_" + vp.botUserID
	}
	_ = vp.sendWSJSON(map[string]interface{}{
		"type":    "voice_update",
		"payload": payload,
	})
}

// EnableVideoTrack hot-plugs an H.264 screen track onto the active publisher PeerConnection
// without tearing down the existing audio track.
func (vp *VoicePlayer) EnableVideoTrack() error {
	vp.renegMu.Lock()
	defer vp.renegMu.Unlock()

	vp.mu.Lock()
	pubPC := vp.pubPC
	chanID := vp.channelID
	answerCh := vp.answerCh
	alreadyActive := vp.videoActive && vp.videoTrack != nil && vp.videoSender != nil
	closing := vp.closing
	vp.mu.Unlock()

	if closing || pubPC == nil || chanID == "" || answerCh == nil {
		return fmt.Errorf("conexao WebRTC nao inicializada para video")
	}
	if alreadyActive {
		vp.SendScreenShareState(chanID, true)
		return nil
	}

	trackID := fmt.Sprintf("video_screen_%d", vp.videoTrackSeq.Add(1))
	videoTrack, err := webrtc.NewTrackLocalStaticSample(
		webrtc.RTPCodecCapability{
			MimeType:    webrtc.MimeTypeH264,
			ClockRate:   90000,
			SDPFmtpLine: "level-asymmetry-allowed=1;packetization-mode=1;profile-level-id=42e01f",
		},
		trackID,
		"screen_music",
	)
	if err != nil {
		return err
	}

	videoSender, err := pubPC.AddTrack(videoTrack)
	if err != nil {
		return err
	}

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
			prevMs := vp.lastPLISent.Load()
			if nowMs-prevMs < 500 || !vp.lastPLISent.CompareAndSwap(prevMs, nowMs) {
				continue
			}
			vp.mu.Lock()
			var idr []byte
			if len(vp.lastIDR) > 0 && !vp.closing && vp.videoTrack == vt {
				idr = make([]byte, len(vp.lastIDR))
				copy(idr, vp.lastIDR)
			}
			vp.mu.Unlock()
			if len(idr) == 0 {
				continue
			}
			if vp.streamMu.TryLock() {
				_ = vt.WriteSample(media.Sample{Data: idr, Duration: 33 * time.Millisecond})
				vp.streamMu.Unlock()
			}
		}
	}(videoSender, videoTrack)

	select {
	case <-answerCh:
	default:
	}

	offer, err := pubPC.CreateOffer(nil)
	if err != nil {
		_ = pubPC.RemoveTrack(videoSender)
		return err
	}
	if err := pubPC.SetLocalDescription(offer); err != nil {
		_ = pubPC.RemoveTrack(videoSender)
		return err
	}

	if err := vp.sendWSJSON(map[string]interface{}{
		"type": "voice_sfu_pub_offer",
		"payload": map[string]interface{}{
			"channel_id": chanID,
			"sdp":        offer.SDP,
			"track_types": map[string]string{
				"audio_music": "mic",
				trackID:       "screen",
			},
			"stream_types": map[string]string{
				"stream_music": "user",
				"screen_music": "screen",
			},
			"reset": false,
		},
	}); err != nil {
		_ = pubPC.RemoveTrack(videoSender)
		return err
	}

	var answerSDP string
	select {
	case answerSDP = <-answerCh:
	case <-time.After(10 * time.Second):
		_ = pubPC.RemoveTrack(videoSender)
		return fmt.Errorf("tempo esgotado ao ativar track de video no SFU")
	}

	if err := pubPC.SetRemoteDescription(webrtc.SessionDescription{
		Type: webrtc.SDPTypeAnswer,
		SDP:  answerSDP,
	}); err != nil {
		_ = pubPC.RemoveTrack(videoSender)
		return err
	}

	vp.mu.Lock()
	vp.videoTrack = videoTrack
	vp.videoSender = videoSender
	vp.videoTrackID = trackID
	vp.videoActive = true
	vp.lastIDR = nil
	vp.mu.Unlock()

	vp.SendScreenShareState(chanID, true)
	log.Printf("[youtube-music] [stream] Track de video ativada via hotplug (%s)", trackID)
	return nil
}

// DisableVideoTrack removes the active screen video track and closes the room screen tile
// while keeping the audio track connected.
func (vp *VoicePlayer) DisableVideoTrack() {
	vp.StopPauseLoop()
	vp.ClearLastIDR()

	vp.renegMu.Lock()
	defer vp.renegMu.Unlock()

	vp.mu.Lock()
	pubPC := vp.pubPC
	chanID := vp.channelID
	answerCh := vp.answerCh
	sender := vp.videoSender
	wasActive := vp.videoActive || sender != nil
	vp.videoTrack = nil
	vp.videoSender = nil
	vp.videoTrackID = ""
	vp.videoActive = false
	vp.mu.Unlock()

	if !wasActive {
		return
	}

	if chanID != "" {
		vp.SendScreenShareState(chanID, false)
	}

	if pubPC != nil && sender != nil && pubPC.ConnectionState() != webrtc.PeerConnectionStateClosed {
		_ = pubPC.RemoveTrack(sender)
		if chanID != "" && answerCh != nil {
			select {
			case <-answerCh:
			default:
			}
			if offer, err := pubPC.CreateOffer(nil); err == nil {
				if err := pubPC.SetLocalDescription(offer); err == nil {
					if err := vp.sendWSJSON(map[string]interface{}{
						"type": "voice_sfu_pub_offer",
						"payload": map[string]interface{}{
							"channel_id": chanID,
							"sdp":        offer.SDP,
							"track_types": map[string]string{
								"audio_music": "mic",
							},
							"stream_types": map[string]string{
								"stream_music": "user",
							},
							"reset": false,
						},
					}); err == nil {
						select {
						case answerSDP := <-answerCh:
							_ = pubPC.SetRemoteDescription(webrtc.SessionDescription{
								Type: webrtc.SDPTypeAnswer,
								SDP:  answerSDP,
							})
						case <-time.After(5 * time.Second):
						}
					}
				}
			}
		}
	}
	log.Printf("[youtube-music] [stream] Track de video desativada (retornando para somente audio)")
}

func (vp *VoicePlayer) Disconnect() {
	vp.StopPauseLoop()

	vp.mu.Lock()
	vp.closing = true
	chanID := vp.channelID
	pubPC := vp.pubPC
	wasSharing := vp.videoActive
	vp.channelID = ""
	vp.channelName = ""
	vp.pubPC = nil
	vp.audioTrack = nil
	vp.videoTrack = nil
	vp.videoSender = nil
	vp.videoTrackID = ""
	vp.videoActive = false
	vp.lastIDR = nil
	vp.answerCh = nil
	vp.remoteDescReady = false
	vp.pendingIce = nil
	vp.botSeenInRoom = false
	vp.mu.Unlock()

	if chanID != "" {
		if wasSharing {
			vp.SendScreenShareState(chanID, false)
		}
		_ = vp.sendWSJSON(map[string]interface{}{
			"type": "voice_leave",
			"payload": map[string]interface{}{
				"channel_id": chanID,
			},
		})
	}

	vp.wsMu.Lock()
	conn := vp.wsConn
	vp.wsConn = nil
	vp.wsMu.Unlock()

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
			if info, err := os.Stat(cand); err == nil && !info.IsDir() {
				return cand
			}
		}
	}
	return ""
}

func (vp *VoicePlayer) MarkDirectAudioURL(trackURL string) {
	key := strings.TrimSpace(trackURL)
	if key == "" {
		return
	}
	vp.mu.Lock()
	if vp.directAudioURLs == nil {
		vp.directAudioURLs = make(map[string]bool)
	}
	vp.directAudioURLs[key] = true
	vp.mu.Unlock()
}

func (vp *VoicePlayer) isKnownDirectAudioURL(trackURL string) bool {
	key := strings.TrimSpace(trackURL)
	if key == "" {
		return false
	}
	if isDirectAudioStreamURL(key) {
		return true
	}
	vp.mu.Lock()
	ok := vp.directAudioURLs != nil && vp.directAudioURLs[key]
	vp.mu.Unlock()
	return ok
}

func (vp *VoicePlayer) runYTDLPResolve(ctx context.Context, ytdlp, target, cookiesPath, formatSelector string, extraArgs ...string) (string, error) {
	if strings.TrimSpace(formatSelector) == "" {
		formatSelector = "bestaudio[ext=webm]/bestaudio/best"
	}
	args := []string{
		"-f", formatSelector,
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
		return "", fmt.Errorf("yt-dlp falhou: %v (%s)", err, strings.TrimSpace(stderr.String()))
	}

	for _, line := range strings.Split(string(out), "\n") {
		u := strings.TrimSpace(line)
		if strings.HasPrefix(u, "http://") || strings.HasPrefix(u, "https://") {
			return u, nil
		}
	}
	return "", fmt.Errorf("yt-dlp nao retornou URL de audio valida")
}

func (vp *VoicePlayer) invalidateCachedAudioURL(trackURL string) {
	key := strings.TrimSpace(trackURL)
	vp.mu.Lock()
	if key == "" || vp.cachedTrackURL == key {
		vp.cachedTrackURL = ""
		vp.cachedAudioLang = ""
		vp.cachedAudioURL = ""
		vp.cachedAudioExp = time.Time{}
	}
	vp.mu.Unlock()
}

func (vp *VoicePlayer) resolveStreamAudioURLWithCache(ctx context.Context, trackURL, audioLang string) (string, bool, error) {
	key := strings.TrimSpace(trackURL)
	cleanLang := sanitizeAudioLang(audioLang)
	if vp.isKnownDirectAudioURL(key) {
		log.Printf("[youtube-music] [stream] Stream direto detectado (bypass yt-dlp)")
		return key, false, nil
	}
	vp.mu.Lock()
	if key != "" && vp.cachedTrackURL == key && vp.cachedAudioLang == cleanLang && vp.cachedAudioURL != "" && time.Now().Before(vp.cachedAudioExp) {
		cached := vp.cachedAudioURL
		vp.mu.Unlock()
		log.Printf("[youtube-music] [stream] Usando URL em cache")
		return cached, true, nil
	}
	vp.mu.Unlock()

	if cleanLang != "" {
		log.Printf("[youtube-music] [stream] Resolvendo stream via yt-dlp (audio=%s)", cleanLang)
	} else {
		log.Printf("[youtube-music] [stream] Resolvendo stream via yt-dlp")
	}

	ytdlp := vp.ytdlpPathFn()
	if ytdlp == "" {
		return "", false, fmt.Errorf("yt-dlp nao encontrado no servidor")
	}

	target := key
	if !strings.HasPrefix(strings.ToLower(target), "http://") && !strings.HasPrefix(strings.ToLower(target), "https://") {
		target = "ytsearch1:" + target
	}

	isYT := isYouTubeTarget(target)
	formatSelector := "bestaudio[ext=webm]/bestaudio/best"
	if isYT {
		formatSelector = buildYTDLPAudioFormatSelector(cleanLang)
	}
	cookiesPath := vp.cookiesPathFn()
	cookiesActive := isYT && hasCookiesFile(cookiesPath)
	fallbackClient := "youtube:player_client=android,ios,tv_embedded"
	if cookiesActive {
		fallbackClient = "youtube:player_client=web_safari,web,mweb"
	}
	var resolved string
	if u, err := vp.runYTDLPResolve(ctx, ytdlp, target, cookiesPath, formatSelector); err == nil {
		resolved = u
	} else if !isYT {
		return "", false, err
	} else {
		// Automatic fallback client profile when YouTube bot check/cookies error occurs
		if u2, err2 := vp.runYTDLPResolve(ctx, ytdlp, target, cookiesPath, formatSelector, "--extractor-args", fallbackClient); err2 == nil {
			resolved = u2
		} else {
			combined := err.Error() + " " + err2.Error()
			if isYouTubeAgeRestrictedError(combined) {
				return "", false, fmt.Errorf(ageRestrictedMsg)
			}
			lowerCombined := strings.ToLower(combined)
			if strings.Contains(lowerCombined, "sign in") || strings.Contains(lowerCombined, "cookie") || strings.Contains(lowerCombined, "bot") {
				return "", false, fmt.Errorf("YouTube exigiu verificacao/cookies. Atualize o cookies.txt nas configuracoes do plugin")
			}
			return "", false, err
		}
	}

	if key != "" && resolved != "" {
		vp.mu.Lock()
		vp.cachedTrackURL = key
		vp.cachedAudioLang = cleanLang
		vp.cachedAudioURL = resolved
		vp.cachedAudioExp = time.Now().Add(20 * time.Minute)
		vp.mu.Unlock()
	}
	return resolved, false, nil
}

func (vp *VoicePlayer) resolveStreamAudioURL(ctx context.Context, trackURL string) (string, error) {
	u, _, err := vp.resolveStreamAudioURLWithCache(ctx, trackURL, "")
	return u, err
}

func (vp *VoicePlayer) PlayStream(
	ctx context.Context,
	trackURL string,
	volumePercent int,
	startSec int,
	isPausedFn func() bool,
	onProgressSec func(sec int),
) (finishedNormally bool, err error) {
	return vp.PlayStreamWithAudio(ctx, trackURL, "", volumePercent, startSec, isPausedFn, onProgressSec)
}

func (vp *VoicePlayer) PlayStreamWithAudio(
	ctx context.Context,
	trackURL string,
	audioLang string,
	volumePercent int,
	startSec int,
	isPausedFn func() bool,
	onProgressSec func(sec int),
) (finishedNormally bool, err error) {
	vp.BeginPlaybackEpoch()
	vp.StopPauseLoop()
	vp.streamMu.Lock()
	defer vp.streamMu.Unlock()

	vp.mu.Lock()
	track := vp.audioTrack
	vp.mu.Unlock()
	if track == nil {
		return false, fmt.Errorf("trilha de audio WebRTC nao inicializada")
	}

	vp.SetVolume(volumePercent)

	ffmpegPath := findFFmpegBinary()
	if ffmpegPath == "" {
		return false, fmt.Errorf("ffmpeg nao encontrado no servidor")
	}

	audioURL, fromCache, err := vp.resolveStreamAudioURLWithCache(ctx, trackURL, audioLang)
	if err != nil {
		return false, err
	}

	wroteAny, finishedNormally, err := vp.playStreamWithAudioURL(ctx, track, ffmpegPath, audioURL, startSec, isPausedFn, onProgressSec)
	if err != nil && !wroteAny && ctx.Err() == nil {
		log.Printf("[youtube-music] [stream] Falha ao abrir audio (%v) - tentando novamente a mesma URL", err)
		select {
		case <-ctx.Done():
			return false, nil
		case <-time.After(400 * time.Millisecond):
		}
		wroteAny, finishedNormally, err = vp.playStreamWithAudioURL(ctx, track, ffmpegPath, audioURL, startSec, isPausedFn, onProgressSec)
	}
	if err != nil && !wroteAny && ctx.Err() == nil {
		log.Printf("[youtube-music] [stream] Revalidando URL via yt-dlp apos falha inicial (%v)", err)
		_ = fromCache
		vp.invalidateCachedAudioURL(trackURL)
		freshURL, _, resolveErr := vp.resolveStreamAudioURLWithCache(ctx, trackURL, audioLang)
		if resolveErr == nil && freshURL != "" {
			_, finishedNormally, err = vp.playStreamWithAudioURL(ctx, track, ffmpegPath, freshURL, startSec, isPausedFn, onProgressSec)
		}
	}
	return finishedNormally, err
}

func (vp *VoicePlayer) playStreamWithAudioURL(
	ctx context.Context,
	track *webrtc.TrackLocalStaticSample,
	ffmpegPath string,
	audioURL string,
	startSec int,
	isPausedFn func() bool,
	onProgressSec func(sec int),
) (wroteAnyFrame bool, finishedNormally bool, err error) {
	decArgs := []string{
		"-hide_banner",
		"-loglevel", "error",
		"-reconnect", "1",
		"-reconnect_streamed", "1",
		"-reconnect_on_network_error", "1",
		"-reconnect_on_http_error", "4xx,5xx",
		"-reconnect_delay_max", "5",
	}
	if startSec > 0 {
		log.Printf("[youtube-music] [stream] Seek direto via FFmpeg (-ss %ds)", startSec)
		decArgs = append(decArgs, "-ss", strconv.Itoa(startSec))
	}
	decArgs = append(decArgs,
		"-i", audioURL,
		"-vn",
		"-f", "s16le",
		"-ar", "48000",
		"-ac", "2",
		"pipe:1",
	)

	encArgs := []string{
		"-hide_banner",
		"-loglevel", "error",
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

	cmdDec := exec.Command(ffmpegPath, decArgs...)
	decStdout, err := cmdDec.StdoutPipe()
	if err != nil {
		return false, false, err
	}
	var decStderr bytes.Buffer
	cmdDec.Stderr = &decStderr

	cmdEnc := exec.Command(ffmpegPath, encArgs...)
	encStdin, err := cmdEnc.StdinPipe()
	if err != nil {
		return false, false, err
	}
	encStdout, err := cmdEnc.StdoutPipe()
	if err != nil {
		return false, false, err
	}
	var encStderr bytes.Buffer
	cmdEnc.Stderr = &encStderr

	if err := cmdEnc.Start(); err != nil {
		return false, false, fmt.Errorf("falha ao iniciar encoder ffmpeg: %w", err)
	}
	if err := cmdDec.Start(); err != nil {
		if cmdEnc.Process != nil {
			_ = cmdEnc.Process.Kill()
		}
		_ = cmdEnc.Wait()
		return false, false, fmt.Errorf("falha ao iniciar decoder ffmpeg: %w", err)
	}

	doneWatch := make(chan struct{})
	go func() {
		select {
		case <-ctx.Done():
			if cmdDec.Process != nil {
				_ = cmdDec.Process.Kill()
			}
			if cmdEnc.Process != nil {
				_ = cmdEnc.Process.Kill()
			}
		case <-doneWatch:
		}
	}()

	// Real-time PCM gain pump (updates volume instantaneously without restarting ffmpeg)
	go func() {
		defer encStdin.Close()
		buf := make([]byte, 3840) // 20ms stereo 48kHz s16le
		carry := 0
		for {
			n, rErr := decStdout.Read(buf[carry:])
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
				if _, wErr := encStdin.Write(buf[:even]); wErr != nil {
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
	}()

	var cleanupOnce sync.Once
	cleanupProcs := func() {
		cleanupOnce.Do(func() {
			close(doneWatch)
			if cmdDec.Process != nil {
				_ = cmdDec.Process.Kill()
			}
			if cmdEnc.Process != nil {
				_ = cmdEnc.Process.Kill()
			}
			_ = cmdDec.Wait()
			_ = cmdEnc.Wait()
		})
	}
	defer cleanupProcs()

	ogg, _, err := oggreader.NewWith(encStdout)
	if err != nil {
		cleanupProcs()
		errMsg := strings.TrimSpace(decStderr.String() + " " + encStderr.String())
		if errMsg != "" {
			return false, false, fmt.Errorf("falha ao abrir stream Ogg Opus (%v): %s", err, errMsg)
		}
		return false, false, fmt.Errorf("falha ao abrir stream Ogg Opus: %w", err)
	}

	vp.SendSpeaking(true)
	defer vp.SendSpeaking(false)

	var lastGranule uint64
	var playedDuration time.Duration
	lastReportedSec := startSec
	nextSendAt := time.Now()
	wasPaused := false
	wroteAnyFrame = false

	for {
		if ctx.Err() != nil {
			return wroteAnyFrame, false, nil
		}

		if isPausedFn != nil && isPausedFn() {
			if !wasPaused {
				wasPaused = true
				vp.SendSpeaking(false)
			}
			_ = track.WriteSample(media.Sample{
				Data:     opusSilenceFrame,
				Duration: 20 * time.Millisecond,
			})
			select {
			case <-ctx.Done():
				return wroteAnyFrame, false, nil
			case <-time.After(20 * time.Millisecond):
			}
			continue
		} else if wasPaused {
			wasPaused = false
			vp.SendSpeaking(true)
			nextSendAt = time.Now()
		}

		pageData, pageHeader, readErr := ogg.ParseNextPage()
		if readErr != nil {
			if ctx.Err() != nil {
				return wroteAnyFrame, false, nil
			}
			if !wroteAnyFrame {
				cleanupProcs()
				errMsg := strings.TrimSpace(decStderr.String() + " " + encStderr.String())
				if errMsg != "" {
					return false, false, fmt.Errorf("stream encerrado sem quadros de audio: %s", errMsg)
				}
				return false, false, fmt.Errorf("stream encerrado sem quadros de audio")
			}
			if readErr == io.EOF {
				return wroteAnyFrame, true, nil
			}
			cleanupProcs()
			errMsg := strings.TrimSpace(decStderr.String() + " " + encStderr.String())
			if errMsg != "" {
				return wroteAnyFrame, false, fmt.Errorf("stream encerrado (%v): %s", readErr, errMsg)
			}
			return wroteAnyFrame, true, nil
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

		now := time.Now()
		if wait := nextSendAt.Sub(now); wait > 0 {
			select {
			case <-ctx.Done():
				return wroteAnyFrame, false, nil
			case <-time.After(wait):
			}
		} else if -wait > 250*time.Millisecond {
			nextSendAt = time.Now()
		}

		if writeErr := track.WriteSample(media.Sample{
			Data:     pageData,
			Duration: sampleDur,
		}); writeErr != nil {
			return wroteAnyFrame, false, writeErr
		}

		if !wroteAnyFrame {
			wroteAnyFrame = true
			if onProgressSec != nil {
				onProgressSec(startSec)
			}
		}

		nextSendAt = nextSendAt.Add(sampleDur)
		playedDuration += sampleDur
		curSec := startSec + int(playedDuration.Seconds())
		if curSec != lastReportedSec && onProgressSec != nil {
			lastReportedSec = curSec
			onProgressSec(curSec)
		}
	}
}
