package main

import (
	"bytes"
	"context"
	"crypto/subtle"
	"crypto/tls"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

const pluginVersion = "0.1.16"

type PluginConfig struct {
	TextChannelID         string `json:"text_channel_id"`
	JellyfinURL           string `json:"jellyfin_url"`
	JellyfinAPIKey        string `json:"jellyfin_api_key"`
	JellyfinUsername      string `json:"jellyfin_username"`
	DefaultQuality        string `json:"default_quality"`
	DefaultFPS            string `json:"default_fps"`
	VideoEncoder          string `json:"video_encoder"`
	PreferredAudioLang    string `json:"preferred_audio_lang"`
	PreferredSubtitleLang string `json:"preferred_subtitle_lang"`
	DefaultVolume         int    `json:"default_volume"`
	IdleTimeoutSeconds    int    `json:"idle_timeout_seconds"`
	AutoDeleteRequests    bool   `json:"auto_delete_requests"`
	BotName               string `json:"bot_name"`
	BotAvatarURL          string `json:"bot_avatar_url"`
}

type PersistedState struct {
	PlayerChannelID string `json:"player_channel_id"`
	PlayerMessageID string `json:"player_message_id"`
}

type WatchQueueTrack struct {
	ItemID          string              `json:"item_id"`
	SeriesID        string              `json:"series_id,omitempty"`
	SeasonID        string              `json:"season_id,omitempty"`
	Title           string              `json:"title"`
	Subtitle        string              `json:"subtitle,omitempty"`
	Kind            string              `json:"kind,omitempty"`
	Year            int                 `json:"year,omitempty"`
	DurationSec     int                 `json:"duration_sec"`
	DurationLabel   string              `json:"duration_label"`
	Thumbnail       string              `json:"thumbnail,omitempty"`
	Overview        string              `json:"overview,omitempty"`
	RequestedBy     string              `json:"requested_by,omitempty"`
	MediaSourceID   string              `json:"media_source_id,omitempty"`
	SourceMaxHeight int                 `json:"source_max_height,omitempty"`
	AudioStreams    []WatchStreamOption `json:"audio_streams,omitempty"`
	SubtitleStreams []WatchStreamOption `json:"subtitle_streams,omitempty"`
}

type WatchCardQueueItem struct {
	Index         int    `json:"index"`
	ItemID        string `json:"item_id,omitempty"`
	Title         string `json:"title"`
	Subtitle      string `json:"subtitle,omitempty"`
	Kind          string `json:"kind,omitempty"`
	DurationLabel string `json:"duration_label,omitempty"`
	Thumbnail     string `json:"thumbnail,omitempty"`
	Overview      string `json:"overview,omitempty"`
	RequestedBy   string `json:"requested_by,omitempty"`
}

type WatchCardNowPlaying struct {
	ItemID        string `json:"item_id,omitempty"`
	Title         string `json:"title"`
	Subtitle      string `json:"subtitle,omitempty"`
	Kind          string `json:"kind,omitempty"`
	Year          int    `json:"year,omitempty"`
	DurationSec   int    `json:"duration_sec"`
	DurationLabel string `json:"duration_label,omitempty"`
	Thumbnail     string `json:"thumbnail,omitempty"`
	Overview      string `json:"overview,omitempty"`
	RequestedBy   string `json:"requested_by,omitempty"`
}

type WatchCardPayload struct {
	PluginID          string               `json:"plugin_id"`
	Kind              string               `json:"kind"`
	Title             string               `json:"title"`
	Subtitle          string               `json:"subtitle"`
	AccentColor       string               `json:"accent_color"`
	VoiceChannelName  string               `json:"voice_channel_name,omitempty"`
	IsPlaying         bool                 `json:"is_playing"`
	IsPaused          bool                 `json:"is_paused"`
	LoopMode          string               `json:"loop_mode,omitempty"`
	Quality           string               `json:"quality"`
	SourceMaxHeight   int                  `json:"source_max_height,omitempty"`
	QualityOptions    []WatchQualityOption `json:"quality_options,omitempty"`
	FPS               int                  `json:"fps"`
	Volume            int                  `json:"volume"`
	ElapsedSec        int                  `json:"elapsed_sec"`
	DurationSec       int                  `json:"duration_sec"`
	PositionUpdatedAt int64                `json:"position_updated_at,omitempty"`
	AudioIndex        int                  `json:"audio_index"`
	SubtitleIndex     int                  `json:"subtitle_index"`
	AudioStreams      []WatchStreamOption  `json:"audio_streams,omitempty"`
	SubtitleStreams   []WatchStreamOption  `json:"subtitle_streams,omitempty"`
	StatusNote        string               `json:"status_note,omitempty"`
	NowPlaying        *WatchCardNowPlaying `json:"now_playing,omitempty"`
	Queue             []WatchCardQueueItem `json:"queue"`
	QueuePage         int                  `json:"queue_page"`
	QueueTotalPages   int                  `json:"queue_total_pages"`
	QueueTotal        int                  `json:"queue_total"`
}

type ChatEventPayload struct {
	MessageID        string `json:"message_id"`
	ChannelID        string `json:"channel_id"`
	UserID           string `json:"user_id"`
	Username         string `json:"username"`
	DisplayName      string `json:"display_name"`
	Content          string `json:"content"`
	VoiceChannelID   string `json:"voice_channel_id"`
	VoiceChannelName string `json:"voice_channel_name"`
}

type InteractRequest struct {
	UserID           string `json:"user_id"`
	Username         string `json:"username"`
	DisplayName      string `json:"display_name"`
	IsAdmin          bool   `json:"is_admin"`
	VoiceChannelID   string `json:"voice_channel_id"`
	VoiceChannelName string `json:"voice_channel_name"`
	ChannelID        string `json:"channel_id"`
	MessageID        string `json:"message_id"`
	Action           string `json:"action"`
	Value            string `json:"value"`
}

type WatchEngine struct {
	mu          sync.Mutex
	apiURL      string
	serverID    string
	pluginID    string
	pluginToken string
	botToken    string
	botUserID   string
	dataDir     string
	cfg         PluginConfig
	state       PersistedState
	httpClient  *http.Client

	jf       *JellyfinClient
	streamer *ScreenStreamer

	voiceChannelID    string
	voiceChannelName  string
	isPlaying         bool
	isPaused          bool
	loopMode          string
	quality           string
	fps               int
	volume            int
	elapsedSec        int
	positionUpdatedAt int64
	audioIndex        int
	subtitleIndex     int
	audioFlowing      bool
	statusNote        string
	current           *WatchQueueTrack
	queue             []WatchQueueTrack
	history           []WatchQueueTrack
	queuePage         int
	playSeq           int64
	playCancel        context.CancelFunc
	idleTimer         *time.Timer
	emptyRoomTimer    *time.Timer
}

func newWatchEngine() *WatchEngine {
	apiURL := strings.TrimRight(os.Getenv("BALBURDIA_API_URL"), "/")
	if apiURL == "" {
		apiURL = "http://127.0.0.1:8080"
	}
	eng := &WatchEngine{
		apiURL:        apiURL,
		serverID:      strings.TrimSpace(os.Getenv("BALBURDIA_SERVER_ID")),
		pluginID:      os.Getenv("BALBURDIA_PLUGIN_ID"),
		pluginToken:   os.Getenv("BALBURDIA_PLUGIN_TOKEN"),
		botToken:      os.Getenv("BALBURDIA_BOT_TOKEN"),
		botUserID:     os.Getenv("BALBURDIA_BOT_USER_ID"),
		dataDir:       os.Getenv("BALBURDIA_DATA_DIR"),
		loopMode:      "off",
		quality:       "720p",
		fps:           24,
		volume:        80,
		audioIndex:    -1,
		subtitleIndex: -1,
		queuePage:     1,
		jf:            NewJellyfinClient(),
		httpClient: &http.Client{
			Timeout: 12 * time.Second,
			Transport: &http.Transport{
				TLSClientConfig: &tls.Config{
					InsecureSkipVerify: strings.HasPrefix(apiURL, "https://127.0.0.1") || strings.HasPrefix(apiURL, "https://localhost"),
				},
			},
		},
	}
	if eng.pluginID == "" {
		eng.pluginID = "balburdia-watch"
	}
	eng.jf.SetProxyMeta(eng.pluginID, eng.serverID)
	if eng.dataDir == "" {
		eng.dataDir = "."
	}
	_ = os.MkdirAll(eng.dataDir, 0755)
	eng.loadState()
	eng.applyConfigRaw([]byte(os.Getenv("BALBURDIA_CONFIG_JSON")))
	eng.streamer = NewScreenStreamer(
		eng.apiURL,
		eng.botToken,
		eng.botUserID,
		eng.volume,
		eng.handleRoomOccupancyChange,
	)
	return eng
}

func (e *WatchEngine) stateFilePath() string {
	return filepath.Join(e.dataDir, "state.json")
}

func (e *WatchEngine) loadState() {
	raw, err := os.ReadFile(e.stateFilePath())
	if err != nil {
		return
	}
	_ = json.Unmarshal(raw, &e.state)
}

func (e *WatchEngine) saveState() {
	raw, _ := json.MarshalIndent(e.state, "", "  ")
	_ = os.WriteFile(e.stateFilePath(), raw, 0600)
}

func parseConfigFPS(raw interface{}) int {
	switch v := raw.(type) {
	case string:
		if strings.TrimSpace(v) == "30" {
			return 30
		}
	case float64:
		if int(v) == 30 {
			return 30
		}
	case int:
		if v == 30 {
			return 30
		}
	}
	return 24
}

func (e *WatchEngine) applyConfigRaw(raw []byte) {
	if len(bytes.TrimSpace(raw)) == 0 {
		return
	}
	var m map[string]interface{}
	if json.Unmarshal(raw, &m) != nil {
		return
	}

	e.mu.Lock()
	cfg := e.cfg
	if cfg.DefaultVolume == 0 {
		cfg.DefaultVolume = 80
	}
	if cfg.IdleTimeoutSeconds == 0 {
		cfg.IdleTimeoutSeconds = 45
	}
	if cfg.BotName == "" {
		cfg.BotName = "Balburdia Watch"
	}
	if cfg.DefaultQuality == "" {
		cfg.DefaultQuality = "720p"
	}
	if cfg.DefaultFPS == "" {
		cfg.DefaultFPS = "24"
	}
	if cfg.VideoEncoder == "" {
		cfg.VideoEncoder = "cpu"
	}

	if v, ok := m["text_channel_id"].(string); ok {
		cfg.TextChannelID = strings.TrimSpace(v)
	}
	if v, ok := m["jellyfin_url"].(string); ok {
		cfg.JellyfinURL = strings.TrimSpace(v)
	}
	if v, ok := m["jellyfin_api_key"].(string); ok {
		cfg.JellyfinAPIKey = strings.TrimSpace(v)
	}
	if v, ok := m["jellyfin_username"].(string); ok {
		cfg.JellyfinUsername = strings.TrimSpace(v)
	}
	if v, ok := m["default_quality"].(string); ok && strings.TrimSpace(v) != "" {
		qKey, _ := resolveQualityProfile(v)
		cfg.DefaultQuality = qKey
		e.quality = qKey
	}
	if rawFPS, ok := m["default_fps"]; ok {
		parsedFPS := parseConfigFPS(rawFPS)
		cfg.DefaultFPS = strconv.Itoa(parsedFPS)
		e.fps = parsedFPS
	}
	if v, ok := m["video_encoder"].(string); ok && strings.TrimSpace(v) != "" {
		cfg.VideoEncoder = normalizeVideoEncoder(v)
	}
	if v, ok := m["preferred_audio_lang"].(string); ok {
		cfg.PreferredAudioLang = strings.ToLower(strings.TrimSpace(v))
	}
	if v, ok := m["preferred_subtitle_lang"].(string); ok {
		cfg.PreferredSubtitleLang = strings.ToLower(strings.TrimSpace(v))
	}
	if v, ok := m["bot_name"].(string); ok && strings.TrimSpace(v) != "" {
		cfg.BotName = strings.TrimSpace(v)
	}
	if v, ok := m["bot_avatar_url"].(string); ok {
		cfg.BotAvatarURL = strings.TrimSpace(v)
	}
	if v, ok := m["auto_delete_requests"].(bool); ok {
		cfg.AutoDeleteRequests = v
	}
	if v, ok := m["default_volume"].(float64); ok && v >= 10 && v <= 150 {
		cfg.DefaultVolume = int(v)
		if e.current == nil {
			e.volume = cfg.DefaultVolume
		}
	}
	if v, ok := m["idle_timeout_seconds"].(float64); ok && v >= 5 && v <= 3600 {
		cfg.IdleTimeoutSeconds = int(v)
	}
	e.cfg = cfg
	e.mu.Unlock()

	validatedURL, valErr := ValidateJellyfinBaseURL(cfg.JellyfinURL, e.serverID)
	if valErr == nil {
		e.jf.Configure(validatedURL, cfg.JellyfinAPIKey, cfg.JellyfinUsername)
	} else {
		e.jf.Configure("", "", cfg.JellyfinUsername)
	}

	if e.streamer != nil {
		e.streamer.SetVolume(cfg.DefaultVolume)
		e.streamer.SetVideoEncoder(cfg.VideoEncoder)
	}
}

func (e *WatchEngine) buildCardJSON() string {
	e.mu.Lock()
	defer e.mu.Unlock()

	perPage := 8
	total := len(e.queue)
	totalPages := 1
	if total > 0 {
		totalPages = (total + perPage - 1) / perPage
	}
	if e.queuePage < 1 {
		e.queuePage = 1
	}
	if e.queuePage > totalPages {
		e.queuePage = totalPages
	}

	start := (e.queuePage - 1) * perPage
	end := min(total, start+perPage)
	pageItems := make([]WatchCardQueueItem, 0, max(0, end-start))
	for i := start; i < end; i++ {
		tr := e.queue[i]
		pageItems = append(pageItems, WatchCardQueueItem{
			Index:         i,
			ItemID:        tr.ItemID,
			Title:         tr.Title,
			Subtitle:      tr.Subtitle,
			Kind:          tr.Kind,
			DurationLabel: tr.DurationLabel,
			Thumbnail:     tr.Thumbnail,
			Overview:      tr.Overview,
			RequestedBy:   tr.RequestedBy,
		})
	}

	var np *WatchCardNowPlaying
	var audioStreams, subtitleStreams []WatchStreamOption
	durSec := 0
	if e.current != nil {
		durSec = e.current.DurationSec
		audioStreams = e.current.AudioStreams
		subtitleStreams = e.current.SubtitleStreams
		np = &WatchCardNowPlaying{
			ItemID:        e.current.ItemID,
			Title:         e.current.Title,
			Subtitle:      e.current.Subtitle,
			Kind:          e.current.Kind,
			Year:          e.current.Year,
			DurationSec:   e.current.DurationSec,
			DurationLabel: e.current.DurationLabel,
			Thumbnail:     e.current.Thumbnail,
			Overview:      e.current.Overview,
			RequestedBy:   e.current.RequestedBy,
		}
	}

	elapsed := max(0, e.elapsedSec)
	if e.isPlaying && !e.isPaused && e.audioFlowing && e.positionUpdatedAt > 0 {
		elapsed += int((time.Now().UnixMilli() - e.positionUpdatedAt) / 1000)
	}
	if durSec > 0 && elapsed > durSec {
		elapsed = durSec
	}

	sourceMaxHeight := 0
	if e.current != nil {
		sourceMaxHeight = e.current.SourceMaxHeight
	}
	effectiveQuality := clampQualityForSource(e.quality, sourceMaxHeight)

	payload := WatchCardPayload{
		PluginID:          e.pluginID,
		Kind:              "watch_player",
		Title:             "Balburdia Watch",
		Subtitle:          "Watch Party",
		AccentColor:       "#8b5cf6",
		VoiceChannelName:  e.voiceChannelName,
		IsPlaying:         e.isPlaying,
		IsPaused:          e.isPaused,
		LoopMode:          e.loopMode,
		Quality:           effectiveQuality,
		SourceMaxHeight:   sourceMaxHeight,
		QualityOptions:    availableQualityOptionsForHeight(sourceMaxHeight),
		FPS:               e.fps,
		Volume:            e.volume,
		ElapsedSec:        elapsed,
		DurationSec:       durSec,
		PositionUpdatedAt: e.positionUpdatedAt,
		AudioIndex:        e.audioIndex,
		SubtitleIndex:     e.subtitleIndex,
		AudioStreams:      audioStreams,
		SubtitleStreams:   subtitleStreams,
		StatusNote:        e.statusNote,
		NowPlaying:        np,
		Queue:             pageItems,
		QueuePage:         e.queuePage,
		QueueTotalPages:   totalPages,
		QueueTotal:        total,
	}
	b, _ := json.Marshal(payload)
	return string(b)
}

func (e *WatchEngine) syncPlayerMessage() error {
	e.mu.Lock()
	targetChan := e.cfg.TextChannelID
	prevChan := e.state.PlayerChannelID
	prevMsg := e.state.PlayerMessageID
	e.mu.Unlock()

	if targetChan == "" {
		return nil
	}

	cardJSON := e.buildCardJSON()
	if prevChan == targetChan && prevMsg != "" {
		ok, status, err := e.editMessage(prevMsg, cardJSON)
		if ok {
			return nil
		}
		if status != http.StatusNotFound && status != http.StatusForbidden {
			log.Printf("[balburdia-watch] Aviso ao editar card (%d): %v", status, err)
		}
	}

	newMsgID, err := e.createMessage(targetChan, cardJSON)
	if err != nil {
		return err
	}

	e.mu.Lock()
	e.state.PlayerChannelID = targetChan
	e.state.PlayerMessageID = newMsgID
	e.saveState()
	e.mu.Unlock()
	return nil
}

func (e *WatchEngine) createMessage(channelID, cardJSON string) (string, error) {
	bodyBytes, _ := json.Marshal(map[string]interface{}{
		"content":  "",
		"bot_card": cardJSON,
	})
	endpoint := fmt.Sprintf("%s/api/messages?channel_id=%s", e.apiURL, url.QueryEscape(channelID))
	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return "", err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+e.botToken)

	resp, err := e.httpClient.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()

	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("POST /api/messages status %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var res struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(raw, &res)
	return res.ID, nil
}

func (e *WatchEngine) editMessage(messageID, cardJSON string) (bool, int, error) {
	bodyBytes, _ := json.Marshal(map[string]interface{}{
		"id":       messageID,
		"content":  "",
		"bot_card": cardJSON,
	})
	endpoint := fmt.Sprintf("%s/api/messages", e.apiURL)
	req, err := http.NewRequest(http.MethodPut, endpoint, bytes.NewReader(bodyBytes))
	if err != nil {
		return false, 0, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+e.botToken)

	resp, err := e.httpClient.Do(req)
	if err != nil {
		return false, 0, err
	}
	defer resp.Body.Close()

	if resp.StatusCode >= 200 && resp.StatusCode < 300 {
		return true, resp.StatusCode, nil
	}
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 8<<10))
	return false, resp.StatusCode, fmt.Errorf("%s", strings.TrimSpace(string(raw)))
}

func (e *WatchEngine) deleteMessage(messageID string) {
	if strings.TrimSpace(messageID) == "" {
		return
	}
	endpoint := fmt.Sprintf("%s/api/messages?id=%s", e.apiURL, url.QueryEscape(messageID))
	req, err := http.NewRequest(http.MethodDelete, endpoint, nil)
	if err != nil {
		return
	}
	req.Header.Set("Authorization", "Bearer "+e.botToken)
	resp, err := e.httpClient.Do(req)
	if err == nil {
		_ = resp.Body.Close()
	}
}

func (e *WatchEngine) getTimeoutSecondsLocked() int {
	if e.cfg.IdleTimeoutSeconds >= 5 {
		return e.cfg.IdleTimeoutSeconds
	}
	return 45
}

func (e *WatchEngine) cancelIdleTimerLocked() {
	if e.idleTimer != nil {
		e.idleTimer.Stop()
		e.idleTimer = nil
	}
}

func (e *WatchEngine) cancelEmptyRoomTimerLocked() {
	if e.emptyRoomTimer != nil {
		e.emptyRoomTimer.Stop()
		e.emptyRoomTimer = nil
	}
}

func (e *WatchEngine) scheduleIdleDisconnectLocked() {
	e.cancelIdleTimerLocked()
	if e.voiceChannelID == "" {
		return
	}
	secs := e.getTimeoutSecondsLocked()
	e.idleTimer = time.AfterFunc(time.Duration(secs)*time.Second, func() {
		e.mu.Lock()
		if e.current != nil || len(e.queue) > 0 || e.voiceChannelID == "" {
			e.mu.Unlock()
			return
		}
		e.cancelIdleTimerLocked()
		e.cancelEmptyRoomTimerLocked()
		e.voiceChannelID = ""
		e.voiceChannelName = ""
		e.isPlaying = false
		e.isPaused = false
		e.elapsedSec = 0
		e.positionUpdatedAt = 0
		e.audioFlowing = false
		e.statusNote = fmt.Sprintf("Desconectado apos %ds sem musicas na fila.", secs)
		e.mu.Unlock()

		log.Printf("[balburdia-watch] [voice] Desconectando por inatividade (%ds sem transmissao)", secs)
		e.streamer.Disconnect()
		_ = e.syncPlayerMessage()
	})
}

func (e *WatchEngine) scheduleEmptyRoomDisconnectLocked() {
	if e.emptyRoomTimer != nil || e.voiceChannelID == "" {
		return
	}
	secs := e.getTimeoutSecondsLocked()
	log.Printf("[balburdia-watch] [voice] Sala vazia - desconectando em %ds", secs)
	e.emptyRoomTimer = time.AfterFunc(time.Duration(secs)*time.Second, func() {
		e.mu.Lock()
		if e.voiceChannelID == "" {
			e.mu.Unlock()
			return
		}
		e.cancelIdleTimerLocked()
		e.cancelEmptyRoomTimerLocked()
		e.stopPlaybackLocked()
		e.current = nil
		e.queue = nil
		e.history = nil
		e.isPlaying = false
		e.isPaused = false
		e.queuePage = 1
		e.voiceChannelID = ""
		e.voiceChannelName = ""
		e.statusNote = fmt.Sprintf("Sala de voz vazia por %ds. Bot desconectado.", secs)
		e.mu.Unlock()

		log.Printf("[balburdia-watch] [voice] Sala permaneceu vazia por %ds - bot desconectado", secs)
		e.streamer.Disconnect()
		_ = e.syncPlayerMessage()
	})
}

func (e *WatchEngine) stopPlaybackLocked() {
	e.playSeq++
	if e.playCancel != nil {
		e.playCancel()
		e.playCancel = nil
	}
	e.audioFlowing = false
	e.positionUpdatedAt = 0
}

func selectPreferredTrackIndex(streams []WatchStreamOption, preferredLang string, fallbackFirst bool) int {
	if len(streams) == 0 {
		return -1
	}
	pref := strings.ToLower(strings.TrimSpace(preferredLang))
	if pref == "off" || pref == "none" {
		return -1
	}
	if pref != "" {
		for _, s := range streams {
			if s.Language == pref || strings.HasPrefix(s.Language, pref) {
				return s.Index
			}
		}
	}
	if fallbackFirst {
		return streams[0].Index
	}
	return -1
}

func hasTrackIndex(streams []WatchStreamOption, idx int) bool {
	for _, s := range streams {
		if s.Index == idx {
			return true
		}
	}
	return false
}

func (e *WatchEngine) startCurrentTrackLocked(startSec int, preserveSelectedStreams bool) {
	if e.current == nil || e.voiceChannelID == "" {
		return
	}
	if startSec < 0 {
		startSec = 0
	}
	if e.current.DurationSec > 0 && startSec >= e.current.DurationSec {
		startSec = max(0, e.current.DurationSec-1)
	}

	e.streamer.BeginPlaybackEpoch()
	e.cancelIdleTimerLocked()
	e.stopPlaybackLocked()
	if !preserveSelectedStreams {
		e.streamer.ClearLastIDR()
	}

	if !preserveSelectedStreams || !hasTrackIndex(e.current.AudioStreams, e.audioIndex) {
		e.audioIndex = selectPreferredTrackIndex(e.current.AudioStreams, e.cfg.PreferredAudioLang, true)
	}
	if !preserveSelectedStreams || (e.subtitleIndex >= 0 && !hasTrackIndex(e.current.SubtitleStreams, e.subtitleIndex)) {
		e.subtitleIndex = selectPreferredTrackIndex(e.current.SubtitleStreams, e.cfg.PreferredSubtitleLang, false)
	}

	e.playSeq++
	seq := e.playSeq
	ctx, cancel := context.WithCancel(context.Background())
	e.playCancel = cancel
	e.isPlaying = true
	e.isPaused = false
	e.elapsedSec = startSec
	e.positionUpdatedAt = 0
	e.audioFlowing = false

	track := *e.current
	voiceID := e.voiceChannelID
	voiceName := e.voiceChannelName
	volumePercent := e.volume
	quality := clampQualityForSource(e.quality, track.SourceMaxHeight)
	fps := e.fps
	audioIdx := e.audioIndex
	subIdx := e.subtitleIndex

	go e.runTrackLoop(ctx, seq, track, voiceID, voiceName, volumePercent, quality, fps, audioIdx, subIdx, startSec)
}

func findSubtitleOption(streams []WatchStreamOption, idx int) (WatchStreamOption, bool) {
	for _, s := range streams {
		if s.Index == idx {
			return s, true
		}
	}
	return WatchStreamOption{}, false
}

func (e *WatchEngine) runTrackLoop(
	ctx context.Context,
	seq int64,
	track WatchQueueTrack,
	voiceID, voiceName string,
	volumePercent int,
	quality string,
	fps, audioIdx, subIdx, startSec int,
) {
	baseURL, apiKey, _ := e.jf.SnapshotAuth()
	if baseURL == "" || apiKey == "" {
		e.mu.Lock()
		if e.playSeq == seq {
			e.isPlaying = false
			e.statusNote = "Jellyfin nao configurado. Preencha URL e API Key nas configuracoes do plugin."
		}
		e.mu.Unlock()
		_ = e.syncPlayerMessage()
		return
	}

	jellyfinSubIdx := subIdx
	localSubPath := ""
	subMode := "off"
	if subIdx >= 0 {
		opt, found := findSubtitleOption(track.SubtitleStreams, subIdx)
		canLocalSub := (!found || opt.IsText || opt.Codec == "") && ffmpegSupportsSubtitlesFilter(findFFmpegBinary())
		if canLocalSub {
			dlCtx, dlCancel := context.WithTimeout(ctx, 8*time.Second)
			rawSub, subExt, dlErr := e.jf.DownloadSubtitle(dlCtx, track.ItemID, track.MediaSourceID, subIdx, opt.Codec)
			dlCancel()
			if dlErr == nil {
				jellyfinSubIdx = -1
				if shifted, hasEvents := shiftSubtitleData(rawSub, subExt, startSec); hasEvents {
					if tmpFile, tmpErr := os.CreateTemp("", "bw-sub-*."+subExt); tmpErr == nil {
						tmpName := tmpFile.Name()
						_, wErr := tmpFile.Write(shifted)
						cErr := tmpFile.Close()
						if wErr == nil && cErr == nil {
							localSubPath = tmpName
							defer os.Remove(tmpName)
							subMode = "local"
						} else {
							_ = os.Remove(tmpName)
							jellyfinSubIdx = subIdx
							subMode = "jellyfin_fallback"
						}
					} else {
						jellyfinSubIdx = subIdx
						subMode = "jellyfin_fallback"
					}
				} else {
					subMode = "local_empty"
				}
			} else {
				log.Printf("[balburdia-watch] [stream] Aviso: falha ao baixar legenda local (%v); usando Jellyfin", dlErr)
				jellyfinSubIdx = subIdx
				subMode = "jellyfin_fallback"
			}
		} else {
			subMode = "jellyfin"
		}
	}

	playSessionID := newPlaySessionID()
	deviceID := e.jf.DeviceID()
	log.Printf("[balburdia-watch] [stream] Transmitindo %q (%s) q=%s fps=%d audio=%d sub=%d sub_mode=%s inicio=%s sala=%q session=%s",
		track.Title, track.DurationLabel, quality, fps, audioIdx, subIdx, subMode, formatWatchDuration(startSec), voiceName, playSessionID)

	e.streamer.SetVolume(volumePercent)
	if err := e.streamer.EnsureConnected(voiceID, voiceName); err != nil {
		log.Printf("[balburdia-watch] Erro ao entrar na sala de voz %s: %v", voiceID, err)
		e.mu.Lock()
		if e.playSeq == seq {
			e.isPlaying = false
			e.isPaused = false
			e.statusNote = fmt.Sprintf("Erro ao entrar na sala de voz: %v", err)
		}
		e.mu.Unlock()
		_ = e.syncPlayerMessage()
		return
	}

	streamURL := BuildTranscodeStreamURL(baseURL, track.ItemID, track.MediaSourceID, quality, fps, audioIdx, jellyfinSubIdx, startSec, playSessionID, deviceID)
	stoppedFirstSession := false
	defer func() {
		if stoppedFirstSession {
			return
		}
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 4*time.Second)
		defer stopCancel()
		e.jf.StopActiveEncoding(stopCtx, playSessionID)
	}()

	gotFirstFrame := false
	onFirstFrame := func() {
		gotFirstFrame = true
		e.mu.Lock()
		if e.playSeq == seq && !e.isPaused {
			e.audioFlowing = true
			e.elapsedSec = startSec
			e.positionUpdatedAt = time.Now().UnixMilli()
			e.statusNote = "Transmitindo: " + track.Title
		}
		e.mu.Unlock()
		_ = e.syncPlayerMessage()
	}
	onProgress := func(curSec int) {
		e.mu.Lock()
		if e.playSeq == seq && !e.isPaused {
			e.audioFlowing = true
			e.elapsedSec = curSec
			e.positionUpdatedAt = time.Now().UnixMilli()
		}
		e.mu.Unlock()
	}

	finishedNormally, playErr := e.streamer.StreamAVWithSubtitle(
		ctx,
		streamURL,
		apiKey,
		deviceID,
		quality,
		fps,
		startSec,
		localSubPath,
		onFirstFrame,
		onProgress,
	)

	if localSubPath != "" && playErr != nil && !gotFirstFrame && ctx.Err() == nil {
		log.Printf("[balburdia-watch] [stream] Aviso: legenda local falhou antes do primeiro quadro (%v); tentando fallback pelo Jellyfin", playErr)
		stopCtx, stopCancel := context.WithTimeout(context.Background(), 4*time.Second)
		e.jf.StopActiveEncoding(stopCtx, playSessionID)
		stopCancel()
		stoppedFirstSession = true

		fallbackSessionID := newPlaySessionID()
		fallbackURL := BuildTranscodeStreamURL(baseURL, track.ItemID, track.MediaSourceID, quality, fps, audioIdx, subIdx, startSec, fallbackSessionID, deviceID)
		defer func() {
			fbCtx, fbCancel := context.WithTimeout(context.Background(), 4*time.Second)
			defer fbCancel()
			e.jf.StopActiveEncoding(fbCtx, fallbackSessionID)
		}()

		finishedNormally, playErr = e.streamer.StreamAVWithSubtitle(
			ctx,
			fallbackURL,
			apiKey,
			deviceID,
			quality,
			fps,
			startSec,
			"",
			onFirstFrame,
			onProgress,
		)
	}

	if ctx.Err() != nil {
		return
	}

	e.mu.Lock()
	if e.playSeq != seq {
		e.mu.Unlock()
		return
	}

	if playErr != nil {
		log.Printf("[balburdia-watch] Erro ao transmitir '%s': %v", track.Title, playErr)
		e.statusNote = fmt.Sprintf("Falha ao reproduzir '%s': %v", track.Title, playErr)
	}

	if finishedNormally && playErr == nil && e.current != nil {
		if e.loopMode == "track" || (e.loopMode == "queue" && len(e.queue) == 0) {
			log.Printf("[balburdia-watch] [stream] Repetindo %q (loop=%s)", e.current.Title, e.loopMode)
			e.statusNote = "Repetindo faixa atual"
			e.startCurrentTrackLocked(0, true)
			e.mu.Unlock()
			_ = e.syncPlayerMessage()
			return
		}
		if e.loopMode == "queue" && len(e.queue) > 0 {
			e.queue = append(e.queue, *e.current)
		}
	}

	if e.current != nil {
		e.history = append(e.history, *e.current)
		if len(e.history) > 30 {
			e.history = e.history[len(e.history)-30:]
		}
	}

	if len(e.queue) > 0 && (finishedNormally || playErr == nil || len(e.queue) > 0) {
		nextTr := e.queue[0]
		e.queue = e.queue[1:]
		e.mu.Unlock()

		// Hydrate full audio/subtitle metadata if queued directly from episodes list
		if len(nextTr.AudioStreams) == 0 && len(nextTr.SubtitleStreams) == 0 {
			metaCtx, metaCancel := context.WithTimeout(context.Background(), 8*time.Second)
			if meta, metaErr := e.jf.GetItemPlaybackMeta(metaCtx, nextTr.ItemID); metaErr == nil {
				nextTr = metaToQueueTrack(meta, nextTr.RequestedBy)
			}
			metaCancel()
		}

		e.mu.Lock()
		if e.playSeq != seq {
			e.mu.Unlock()
			return
		}
		e.current = &nextTr
		e.statusNote = "Transmitindo: " + nextTr.Title
		e.startCurrentTrackLocked(0, false)
	} else {
		e.current = nil
		e.isPlaying = false
		e.isPaused = false
		e.elapsedSec = 0
		e.positionUpdatedAt = 0
		e.audioFlowing = false
		if playErr == nil {
			e.statusNote = "Transmissao encerrada."
		}
		e.scheduleIdleDisconnectLocked()
		e.mu.Unlock()
		e.streamer.SendScreenShareState(voiceID, false)
		_ = e.syncPlayerMessage()
		return
	}
	e.mu.Unlock()
	_ = e.syncPlayerMessage()
}

func (e *WatchEngine) handleRoomOccupancyChange(botPresent bool, humanCount int) {
	e.mu.Lock()
	if e.voiceChannelID == "" {
		e.mu.Unlock()
		return
	}
	if !botPresent {
		e.cancelIdleTimerLocked()
		e.cancelEmptyRoomTimerLocked()
		e.stopPlaybackLocked()
		e.current = nil
		e.queue = nil
		e.history = nil
		e.isPlaying = false
		e.isPaused = false
		e.queuePage = 1
		e.voiceChannelID = ""
		e.voiceChannelName = ""
		e.statusNote = "Bot desconectado da sala de voz."
		e.mu.Unlock()

		e.streamer.Disconnect()
		_ = e.syncPlayerMessage()
		return
	}
	if humanCount > 0 {
		e.cancelEmptyRoomTimerLocked()
		e.mu.Unlock()
		return
	}
	e.scheduleEmptyRoomDisconnectLocked()
	e.mu.Unlock()
}

func metaToQueueTrack(meta WatchItemPlaybackMeta, requestedBy string) WatchQueueTrack {
	return WatchQueueTrack{
		ItemID:          meta.ItemID,
		SeriesID:        meta.SeriesID,
		SeasonID:        meta.SeasonID,
		Title:           meta.Title,
		Subtitle:        meta.Subtitle,
		Kind:            meta.Kind,
		Year:            meta.Year,
		DurationSec:     meta.DurationSec,
		DurationLabel:   meta.DurationLabel,
		Thumbnail:       meta.Thumbnail,
		Overview:        meta.Overview,
		RequestedBy:     requestedBy,
		MediaSourceID:   meta.MediaSourceID,
		SourceMaxHeight: meta.SourceMaxHeight,
		AudioStreams:    meta.AudioStreams,
		SubtitleStreams: meta.SubtitleStreams,
	}
}

func (e *WatchEngine) ensureJellyfinConfigured() error {
	e.mu.Lock()
	rawURL := e.cfg.JellyfinURL
	apiKey := e.cfg.JellyfinAPIKey
	user := e.cfg.JellyfinUsername
	srvID := e.serverID
	e.mu.Unlock()

	if strings.TrimSpace(rawURL) == "" || strings.TrimSpace(apiKey) == "" {
		return fmt.Errorf("Jellyfin nao configurado. Preencha URL e API Key nas configuracoes do plugin.")
	}
	validURL, err := ValidateJellyfinBaseURL(rawURL, srvID)
	if err != nil {
		return err
	}
	e.jf.Configure(validURL, apiKey, user)
	return nil
}

func (e *WatchEngine) snapshotCurrentElapsedLocked() int {
	elapsed := max(0, e.elapsedSec)
	if e.isPlaying && !e.isPaused && e.audioFlowing && e.positionUpdatedAt > 0 {
		elapsed += int((time.Now().UnixMilli() - e.positionUpdatedAt) / 1000)
	}
	if e.current != nil && e.current.DurationSec > 0 && elapsed > e.current.DurationSec {
		elapsed = e.current.DurationSec
	}
	return elapsed
}

func (e *WatchEngine) jumpQueueLocked(idx int) (WatchQueueTrack, bool) {
	if idx < 0 || idx >= len(e.queue) {
		return WatchQueueTrack{}, false
	}
	if e.current != nil {
		e.history = append(e.history, *e.current)
	}
	if idx > 0 {
		e.history = append(e.history, e.queue[:idx]...)
	}
	if len(e.history) > 30 {
		e.history = append([]WatchQueueTrack(nil), e.history[len(e.history)-30:]...)
	}
	chosen := e.queue[idx]
	e.queue = append([]WatchQueueTrack(nil), e.queue[idx+1:]...)
	e.queuePage = 1
	return chosen, true
}

func (e *WatchEngine) handleChatEvent(ev ChatEventPayload) {
	e.mu.Lock()
	targetChan := e.cfg.TextChannelID
	autoDelete := e.cfg.AutoDeleteRequests
	curVoiceID := e.voiceChannelID
	e.mu.Unlock()

	if targetChan == "" || ev.ChannelID != targetChan || ev.UserID == e.botUserID {
		return
	}

	prompt := strings.TrimSpace(ev.Content)
	if autoDelete {
		go e.deleteMessage(ev.MessageID)
	}
	if prompt == "" {
		return
	}
	if ev.VoiceChannelID == "" {
		e.mu.Lock()
		e.statusNote = "Entre em um canal de voz antes de pedir uma musica ou playlist."
		e.mu.Unlock()
		_ = e.syncPlayerMessage()
		return
	}
	if curVoiceID != "" && curVoiceID != ev.VoiceChannelID {
		e.mu.Lock()
		e.statusNote = fmt.Sprintf("O bot ja esta tocando em outra sala (%s).", e.voiceChannelName)
		e.mu.Unlock()
		_ = e.syncPlayerMessage()
		return
	}

	if err := e.ensureJellyfinConfigured(); err != nil {
		e.mu.Lock()
		e.statusNote = err.Error()
		e.mu.Unlock()
		_ = e.syncPlayerMessage()
		return
	}

	reqBy := strings.TrimSpace(ev.DisplayName)
	if reqBy == "" {
		reqBy = ev.Username
	}
	ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
	defer cancel()

	items, err := e.jf.SearchCatalog(ctx, prompt)
	if err != nil || len(items) == 0 {
		e.mu.Lock()
		if err != nil {
			e.statusNote = fmt.Sprintf("erro na busca: %v", err)
		} else {
			e.statusNote = "nenhuma faixa disponivel encontrada"
		}
		e.mu.Unlock()
		_ = e.syncPlayerMessage()
		return
	}

	// Pick first movie or first episode of first matching series
	first := items[0]
	targetID := first.ItemID
	if first.Kind == "Series" {
		seasons, sErr := e.jf.GetSeasons(ctx, first.ItemID)
		if sErr == nil && len(seasons) > 0 {
			eps, eErr := e.jf.GetEpisodes(ctx, first.ItemID, seasons[0].SeasonID)
			if eErr == nil && len(eps) > 0 {
				targetID = eps[0].ItemID
			}
		}
	}
	meta, err := e.jf.GetItemPlaybackMeta(ctx, targetID)
	if err != nil {
		e.mu.Lock()
		e.statusNote = fmt.Sprintf("erro na busca: %v", err)
		e.mu.Unlock()
		_ = e.syncPlayerMessage()
		return
	}

	tr := metaToQueueTrack(meta, reqBy)
	e.mu.Lock()
	e.cancelIdleTimerLocked()
	e.cancelEmptyRoomTimerLocked()
	e.voiceChannelID = ev.VoiceChannelID
	e.voiceChannelName = ev.VoiceChannelName
	if e.current == nil {
		e.current = &tr
		e.statusNote = "Transmitindo: " + tr.Title
		e.startCurrentTrackLocked(0, false)
	} else {
		e.queue = append(e.queue, tr)
		e.statusNote = "1 faixa(s) adicionada(s) na fila."
	}
	e.mu.Unlock()
	_ = e.syncPlayerMessage()
}

func parseCatalogSearchInput(raw string) (query, libraryID, sortMode string, startIndex, limit int) {
	trimmed := strings.TrimSpace(raw)
	sortMode = "recent"
	limit = 20
	if strings.HasPrefix(trimmed, "{") {
		var p struct {
			Query      string `json:"query"`
			LibraryID  string `json:"library_id"`
			Sort       string `json:"sort"`
			StartIndex int    `json:"start_index"`
			Limit      int    `json:"limit"`
		}
		if json.Unmarshal([]byte(trimmed), &p) == nil {
			query = strings.TrimSpace(p.Query)
			if cleanLib := strings.TrimSpace(p.LibraryID); isValidJellyfinItemID(cleanLib) {
				libraryID = cleanLib
			}
			if strings.EqualFold(strings.TrimSpace(p.Sort), "az") {
				sortMode = "az"
			}
			if p.StartIndex >= 0 {
				startIndex = p.StartIndex
			}
			if p.Limit > 0 {
				limit = min(50, p.Limit)
			}
			return query, libraryID, sortMode, startIndex, limit
		}
	}
	return trimmed, "", sortMode, 0, limit
}

func (e *WatchEngine) handleInteract(req InteractRequest) map[string]interface{} {
	e.mu.Lock()
	targetChan := e.cfg.TextChannelID
	curVoiceID := e.voiceChannelID
	e.mu.Unlock()

	if targetChan != "" && req.ChannelID != targetChan {
		return map[string]interface{}{"ok": false, "error": "Interacao fora do canal configurado para o player."}
	}

	if req.Action == "libraries" || req.Action == "search" || req.Action == "seasons" || req.Action == "episodes" {
		if err := e.ensureJellyfinConfigured(); err != nil {
			return map[string]interface{}{"ok": false, "error": err.Error()}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		defer cancel()

		switch req.Action {
		case "libraries":
			libs, err := e.jf.GetLibraries(ctx)
			if err != nil {
				return map[string]interface{}{"ok": false, "error": err.Error()}
			}
			return map[string]interface{}{"ok": true, "libraries": libs}
		case "search":
			query, libraryID, sortMode, startIdx, lim := parseCatalogSearchInput(req.Value)
			res, err := e.jf.SearchCatalogPage(ctx, query, libraryID, sortMode, startIdx, lim)
			if err != nil {
				return map[string]interface{}{"ok": false, "error": err.Error()}
			}
			return map[string]interface{}{
				"ok":          true,
				"items":       res.Items,
				"total_count": res.TotalCount,
				"start_index": res.StartIndex,
				"limit":       res.Limit,
			}
		case "seasons":
			seasons, err := e.jf.GetSeasons(ctx, req.Value)
			if err != nil {
				return map[string]interface{}{"ok": false, "error": err.Error()}
			}
			return map[string]interface{}{"ok": true, "seasons": seasons}
		case "episodes":
			var p struct {
				SeriesID string `json:"series_id"`
				SeasonID string `json:"season_id"`
			}
			if json.Unmarshal([]byte(req.Value), &p) != nil || p.SeriesID == "" {
				return map[string]interface{}{"ok": false, "error": "Parametros invalidos"}
			}
			episodes, err := e.jf.GetEpisodes(ctx, p.SeriesID, p.SeasonID)
			if err != nil {
				return map[string]interface{}{"ok": false, "error": err.Error()}
			}
			return map[string]interface{}{"ok": true, "episodes": episodes}
		}
	}

	isQueuePaging := req.Action == "queue_page_prev" || req.Action == "queue_page_next"
	if !isQueuePaging && req.VoiceChannelID == "" {
		if req.Action != "stop" || !req.IsAdmin {
			return map[string]interface{}{"ok": false, "error": "Voce precisa estar em um canal de voz para usar o player."}
		}
	}
	if !isQueuePaging && curVoiceID != "" && req.VoiceChannelID != curVoiceID && !req.IsAdmin {
		return map[string]interface{}{"ok": false, "error": "Entre no mesmo canal de voz do bot para controlar o player."}
	}
	if (req.Action == "play_item" || req.Action == "enqueue_item" || req.Action == "enqueue_season" || req.Action == "play_random") && curVoiceID != "" && req.VoiceChannelID != curVoiceID {
		return map[string]interface{}{"ok": false, "error": "O bot ja esta tocando em outra sala de voz."}
	}

	reqBy := strings.TrimSpace(req.DisplayName)
	if reqBy == "" {
		reqBy = req.Username
	}
	if reqBy == "" {
		reqBy = "Usuario"
	}

	switch req.Action {
	case "play_random":
		if err := e.ensureJellyfinConfigured(); err != nil {
			return map[string]interface{}{"ok": false, "error": err.Error()}
		}

		libraryID := ""
		rawVal := strings.TrimSpace(req.Value)
		if rawVal != "" {
			if strings.HasPrefix(rawVal, "{") {
				var p struct {
					LibraryID string `json:"library_id"`
				}
				if json.Unmarshal([]byte(rawVal), &p) == nil {
					libraryID = strings.TrimSpace(p.LibraryID)
				}
			} else {
				libraryID = rawVal
			}
		}

		e.mu.Lock()
		excludeID := ""
		if e.current != nil {
			if e.current.SeriesID != "" {
				excludeID = e.current.SeriesID
			} else {
				excludeID = e.current.ItemID
			}
		}
		e.mu.Unlock()

		ctx, cancel := context.WithTimeout(context.Background(), 15*time.Second)
		defer cancel()

		chosen, err := e.jf.PickRandomCatalogItem(ctx, libraryID, excludeID)
		if err != nil {
			return map[string]interface{}{"ok": false, "error": err.Error()}
		}

		var tr WatchQueueTrack
		var following []WatchQueueTrack

		if strings.EqualFold(chosen.Kind, "Series") {
			firstEp, restEps, rErr := e.jf.ResolveFirstEpisodeOfSeries(ctx, chosen.ItemID)
			if rErr != nil {
				return map[string]interface{}{"ok": false, "error": rErr.Error()}
			}
			meta, mErr := e.jf.GetItemPlaybackMeta(ctx, firstEp.ItemID)
			if mErr != nil {
				return map[string]interface{}{"ok": false, "error": mErr.Error()}
			}
			if strings.TrimSpace(meta.Overview) == "" {
				if strings.TrimSpace(firstEp.Overview) != "" {
					meta.Overview = strings.TrimSpace(firstEp.Overview)
				} else {
					meta.Overview = strings.TrimSpace(chosen.Overview)
				}
			}
			tr = metaToQueueTrack(meta, reqBy)
			for _, ep := range restEps {
				ov := strings.TrimSpace(ep.Overview)
				if ov == "" {
					ov = strings.TrimSpace(chosen.Overview)
				}
				following = append(following, WatchQueueTrack{
					ItemID:        ep.ItemID,
					SeriesID:      ep.SeriesID,
					SeasonID:      ep.SeasonID,
					Title:         ep.Title,
					Subtitle:      ep.EpisodeCode,
					Kind:          "Episode",
					DurationSec:   ep.DurationSec,
					DurationLabel: ep.DurationLabel,
					Thumbnail:     ep.Thumbnail,
					Overview:      ov,
					RequestedBy:   reqBy,
				})
			}
		} else {
			meta, mErr := e.jf.GetItemPlaybackMeta(ctx, chosen.ItemID)
			if mErr != nil {
				return map[string]interface{}{"ok": false, "error": mErr.Error()}
			}
			if strings.TrimSpace(meta.Overview) == "" {
				meta.Overview = strings.TrimSpace(chosen.Overview)
			}
			tr = metaToQueueTrack(meta, reqBy)
		}

		e.mu.Lock()
		e.cancelIdleTimerLocked()
		e.cancelEmptyRoomTimerLocked()
		e.voiceChannelID = req.VoiceChannelID
		if req.VoiceChannelName != "" {
			e.voiceChannelName = req.VoiceChannelName
		}
		if e.current != nil {
			e.history = append(e.history, *e.current)
		}
		e.current = &tr
		if len(following) > 0 {
			e.queue = append(following, e.queue...)
		}
		e.statusNote = "Aleatório: " + tr.Title
		e.startCurrentTrackLocked(0, false)
		e.mu.Unlock()
		_ = e.syncPlayerMessage()
		return map[string]interface{}{"ok": true, "title": tr.Title, "kind": chosen.Kind}

	case "play_item", "enqueue_item":
		if err := e.ensureJellyfinConfigured(); err != nil {
			return map[string]interface{}{"ok": false, "error": err.Error()}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		defer cancel()

		meta, err := e.jf.GetItemPlaybackMeta(ctx, strings.TrimSpace(req.Value))
		if err != nil {
			return map[string]interface{}{"ok": false, "error": err.Error()}
		}
		tr := metaToQueueTrack(meta, reqBy)

		// When starting a series episode directly, queue remaining episodes in that season automatically
		var following []WatchQueueTrack
		if req.Action == "play_item" && strings.EqualFold(meta.Kind, "Episode") && meta.SeriesID != "" && meta.SeasonID != "" {
			if eps, eErr := e.jf.GetEpisodes(ctx, meta.SeriesID, meta.SeasonID); eErr == nil {
				foundCurrent := false
				for _, ep := range eps {
					if ep.ItemID == meta.ItemID {
						foundCurrent = true
						continue
					}
					if foundCurrent {
						following = append(following, WatchQueueTrack{
							ItemID:        ep.ItemID,
							SeriesID:      ep.SeriesID,
							SeasonID:      ep.SeasonID,
							Title:         ep.Title,
							Subtitle:      ep.EpisodeCode,
							Kind:          "Episode",
							DurationSec:   ep.DurationSec,
							DurationLabel: ep.DurationLabel,
							Thumbnail:     ep.Thumbnail,
							Overview:      ep.Overview,
							RequestedBy:   reqBy,
						})
					}
				}
			}
		}

		e.mu.Lock()
		e.cancelIdleTimerLocked()
		e.cancelEmptyRoomTimerLocked()
		e.voiceChannelID = req.VoiceChannelID
		if req.VoiceChannelName != "" {
			e.voiceChannelName = req.VoiceChannelName
		}
		if req.Action == "play_item" || e.current == nil {
			if e.current != nil {
				e.history = append(e.history, *e.current)
			}
			e.current = &tr
			if len(following) > 0 {
				e.queue = append(following, e.queue...)
			}
			e.statusNote = "Transmitindo: " + tr.Title
			e.startCurrentTrackLocked(0, false)
		} else {
			e.queue = append(e.queue, tr)
			e.statusNote = "1 faixa(s) adicionada(s) na fila."
		}
		e.mu.Unlock()
		_ = e.syncPlayerMessage()
		return map[string]interface{}{"ok": true}

	case "enqueue_season":
		if err := e.ensureJellyfinConfigured(); err != nil {
			return map[string]interface{}{"ok": false, "error": err.Error()}
		}
		var p struct {
			SeriesID string `json:"series_id"`
			SeasonID string `json:"season_id"`
		}
		if json.Unmarshal([]byte(req.Value), &p) != nil || p.SeriesID == "" {
			return map[string]interface{}{"ok": false, "error": "Parametros invalidos"}
		}
		ctx, cancel := context.WithTimeout(context.Background(), 12*time.Second)
		defer cancel()
		eps, err := e.jf.GetEpisodes(ctx, p.SeriesID, p.SeasonID)
		if err != nil {
			return map[string]interface{}{"ok": false, "error": err.Error()}
		}
		if len(eps) == 0 {
			return map[string]interface{}{"ok": false, "error": "nenhuma faixa disponivel encontrada"}
		}

		firstMeta, mErr := e.jf.GetItemPlaybackMeta(ctx, eps[0].ItemID)
		tracks := make([]WatchQueueTrack, 0, len(eps))
		for idx, ep := range eps {
			if idx == 0 && mErr == nil {
				tracks = append(tracks, metaToQueueTrack(firstMeta, reqBy))
			} else {
				tracks = append(tracks, WatchQueueTrack{
					ItemID:        ep.ItemID,
					SeriesID:      ep.SeriesID,
					SeasonID:      ep.SeasonID,
					Title:         ep.Title,
					Subtitle:      ep.EpisodeCode,
					Kind:          "Episode",
					DurationSec:   ep.DurationSec,
					DurationLabel: ep.DurationLabel,
					Thumbnail:     ep.Thumbnail,
					Overview:      ep.Overview,
					RequestedBy:   reqBy,
				})
			}
		}

		e.mu.Lock()
		e.cancelIdleTimerLocked()
		e.cancelEmptyRoomTimerLocked()
		e.voiceChannelID = req.VoiceChannelID
		if req.VoiceChannelName != "" {
			e.voiceChannelName = req.VoiceChannelName
		}
		if e.current == nil {
			first := tracks[0]
			e.current = &first
			e.queue = append(e.queue, tracks[1:]...)
			e.statusNote = "Transmitindo: " + first.Title
			e.startCurrentTrackLocked(0, false)
		} else {
			e.queue = append(e.queue, tracks...)
			e.statusNote = fmt.Sprintf("Temporada adicionada (%d episodios).", len(tracks))
		}
		e.mu.Unlock()
		_ = e.syncPlayerMessage()
		return map[string]interface{}{"ok": true, "message": fmt.Sprintf("Temporada adicionada (%d episodios).", len(tracks))}

	case "play_pause":
		e.mu.Lock()
		if e.current == nil {
			if len(e.queue) > 0 {
				first := e.queue[0]
				e.queue = e.queue[1:]
				e.mu.Unlock()
				if len(first.AudioStreams) == 0 {
					ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
					if meta, err := e.jf.GetItemPlaybackMeta(ctx, first.ItemID); err == nil {
						first = metaToQueueTrack(meta, first.RequestedBy)
					}
					cancel()
				}
				e.mu.Lock()
				e.current = &first
				e.voiceChannelID = req.VoiceChannelID
				if req.VoiceChannelName != "" {
					e.voiceChannelName = req.VoiceChannelName
				}
				e.statusNote = "Transmitindo: " + first.Title
				e.startCurrentTrackLocked(0, false)
				e.mu.Unlock()
				_ = e.syncPlayerMessage()
				return map[string]interface{}{"ok": true}
			}
			e.mu.Unlock()
			return map[string]interface{}{"ok": false, "error": "Nenhum filme ou episodio em reproducao."}
		}

		if !e.isPaused {
			savedSec := e.snapshotCurrentElapsedLocked()
			e.stopPlaybackLocked()
			pauseEpoch := e.streamer.BeginPlaybackEpoch()
			e.isPaused = true
			e.isPlaying = false
			e.elapsedSec = savedSec
			e.statusNote = "Transmissao pausada por " + reqBy
			e.mu.Unlock()
			e.streamer.StartPauseLoopForEpoch(pauseEpoch)
			_ = e.syncPlayerMessage()
			return map[string]interface{}{"ok": true}
		}

		resumeSec := max(0, e.elapsedSec)
		e.statusNote = "Transmissao retomada por " + reqBy
		e.startCurrentTrackLocked(resumeSec, true)
		e.mu.Unlock()
		_ = e.syncPlayerMessage()
		return map[string]interface{}{"ok": true}

	case "seek", "seek_delta":
		e.mu.Lock()
		if e.current == nil {
			e.mu.Unlock()
			return map[string]interface{}{"ok": false, "error": "Nenhum filme ou episodio em reproducao."}
		}
		curElapsed := e.snapshotCurrentElapsedLocked()
		var targetSec int
		var parseErr error
		if req.Action == "seek_delta" {
			delta, err := strconv.Atoi(strings.TrimSpace(req.Value))
			parseErr = err
			targetSec = curElapsed + delta
			if delta < 0 {
				e.statusNote = fmt.Sprintf("Voltou 15s (%s)", reqBy)
			} else {
				e.statusNote = fmt.Sprintf("Avancou 15s (%s)", reqBy)
			}
		} else {
			targetSec, parseErr = strconv.Atoi(strings.TrimSpace(req.Value))
			e.statusNote = fmt.Sprintf("Posicao ajustada para %s (%s)", formatWatchDuration(max(0, targetSec)), reqBy)
		}
		if parseErr != nil {
			e.mu.Unlock()
			return map[string]interface{}{"ok": false, "error": "Posicao de tempo invalida."}
		}
		if targetSec < 0 {
			targetSec = 0
		}
		if e.current.DurationSec > 0 && targetSec >= e.current.DurationSec {
			targetSec = max(0, e.current.DurationSec-1)
		}
		e.startCurrentTrackLocked(targetSec, true)
		e.mu.Unlock()
		_ = e.syncPlayerMessage()
		return map[string]interface{}{"ok": true}

	case "set_quality":
		qKey, prof := resolveQualityProfile(req.Value)
		e.mu.Lock()
		if e.current != nil && e.current.SourceMaxHeight > 0 {
			qKey = clampQualityForSource(qKey, e.current.SourceMaxHeight)
			_, prof = resolveQualityProfile(qKey)
		}
		e.quality = qKey
		if e.current != nil {
			curSec := e.snapshotCurrentElapsedLocked()
			e.streamer.ClearLastIDR()
			e.statusNote = "Qualidade alterada para " + prof.Label
			e.startCurrentTrackLocked(curSec, true)
		} else {
			e.statusNote = "Qualidade alterada para " + prof.Label
		}
		e.mu.Unlock()
		_ = e.syncPlayerMessage()
		return map[string]interface{}{"ok": true}

	case "set_audio":
		idx, err := strconv.Atoi(strings.TrimSpace(req.Value))
		if err != nil {
			return map[string]interface{}{"ok": false, "error": "indice invalido"}
		}
		e.mu.Lock()
		if e.current == nil {
			e.mu.Unlock()
			return map[string]interface{}{"ok": false, "error": "Nenhum filme ou episodio em reproducao."}
		}
		e.audioIndex = idx
		label := strconv.Itoa(idx)
		for _, a := range e.current.AudioStreams {
			if a.Index == idx {
				label = a.Label
				break
			}
		}
		curSec := e.snapshotCurrentElapsedLocked()
		e.statusNote = "Audio alterado para " + label
		e.startCurrentTrackLocked(curSec, true)
		e.mu.Unlock()
		_ = e.syncPlayerMessage()
		return map[string]interface{}{"ok": true}

	case "set_subtitle":
		idx, err := strconv.Atoi(strings.TrimSpace(req.Value))
		if err != nil {
			return map[string]interface{}{"ok": false, "error": "indice invalido"}
		}
		e.mu.Lock()
		if e.current == nil {
			e.mu.Unlock()
			return map[string]interface{}{"ok": false, "error": "Nenhum filme ou episodio em reproducao."}
		}
		e.subtitleIndex = idx
		if idx < 0 {
			e.statusNote = "Legenda desativada por " + reqBy
		} else {
			label := strconv.Itoa(idx)
			for _, s := range e.current.SubtitleStreams {
				if s.Index == idx {
					label = s.Label
					break
				}
			}
			e.statusNote = "Legenda alterada para " + label
		}
		curSec := e.snapshotCurrentElapsedLocked()
		e.startCurrentTrackLocked(curSec, true)
		e.mu.Unlock()
		_ = e.syncPlayerMessage()
		return map[string]interface{}{"ok": true}

	case "next":
		e.mu.Lock()
		if e.current != nil {
			e.stopPlaybackLocked()
			if e.loopMode == "queue" {
				e.queue = append(e.queue, *e.current)
			}
			e.history = append(e.history, *e.current)
			if len(e.queue) > 0 {
				nextTr := e.queue[0]
				e.queue = e.queue[1:]
				e.mu.Unlock()
				if len(nextTr.AudioStreams) == 0 {
					ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
					if meta, err := e.jf.GetItemPlaybackMeta(ctx, nextTr.ItemID); err == nil {
						nextTr = metaToQueueTrack(meta, nextTr.RequestedBy)
					}
					cancel()
				}
				e.mu.Lock()
				e.current = &nextTr
				e.statusNote = "Pulou para: " + nextTr.Title + " (" + reqBy + ")"
				e.startCurrentTrackLocked(0, false)
			} else {
				e.current = nil
				e.isPlaying = false
				e.isPaused = false
				e.elapsedSec = 0
				e.statusNote = "Fila encerrada (" + reqBy + ")."
				e.scheduleIdleDisconnectLocked()
				vID := e.voiceChannelID
				e.mu.Unlock()
				e.streamer.SendScreenShareState(vID, false)
				_ = e.syncPlayerMessage()
				return map[string]interface{}{"ok": true}
			}
		}
		e.mu.Unlock()
		_ = e.syncPlayerMessage()
		return map[string]interface{}{"ok": true}

	case "prev":
		e.mu.Lock()
		if len(e.history) > 0 {
			e.stopPlaybackLocked()
			prevTr := e.history[len(e.history)-1]
			e.history = e.history[:len(e.history)-1]
			if e.current != nil {
				e.queue = append([]WatchQueueTrack{*e.current}, e.queue...)
			}
			e.current = &prevTr
			e.statusNote = "Voltou para: " + prevTr.Title + " (" + reqBy + ")"
			e.startCurrentTrackLocked(0, false)
		}
		e.mu.Unlock()
		_ = e.syncPlayerMessage()
		return map[string]interface{}{"ok": true}

	case "stop":
		e.mu.Lock()
		e.cancelIdleTimerLocked()
		e.cancelEmptyRoomTimerLocked()
		e.stopPlaybackLocked()
		e.current = nil
		e.queue = nil
		e.history = nil
		e.isPlaying = false
		e.isPaused = false
		e.elapsedSec = 0
		e.queuePage = 1
		e.voiceChannelID = ""
		e.voiceChannelName = ""
		e.statusNote = "Transmissao parada por " + reqBy
		e.mu.Unlock()
		e.streamer.Disconnect()
		_ = e.syncPlayerMessage()
		return map[string]interface{}{"ok": true}

	case "loop":
		e.mu.Lock()
		switch e.loopMode {
		case "off":
			e.loopMode = "track"
		case "track":
			e.loopMode = "queue"
		default:
			e.loopMode = "off"
		}
		mode := e.loopMode
		e.statusNote = "Modo repetir: " + mode
		e.mu.Unlock()
		_ = e.syncPlayerMessage()
		return map[string]interface{}{"ok": true, "loop_mode": mode}

	case "vol_down":
		e.mu.Lock()
		e.volume = max(10, e.volume-10)
		newVol := e.volume
		e.statusNote = fmt.Sprintf("Volume ajustado para %d%%", newVol)
		e.mu.Unlock()
		e.streamer.SetVolume(newVol)
		_ = e.syncPlayerMessage()
		return map[string]interface{}{"ok": true}

	case "vol_up":
		e.mu.Lock()
		e.volume = min(150, e.volume+10)
		newVol := e.volume
		e.statusNote = fmt.Sprintf("Volume ajustado para %d%%", newVol)
		e.mu.Unlock()
		e.streamer.SetVolume(newVol)
		_ = e.syncPlayerMessage()
		return map[string]interface{}{"ok": true}

	case "queue_play":
		idx, err := strconv.Atoi(strings.TrimSpace(req.Value))
		e.mu.Lock()
		if err != nil {
			e.mu.Unlock()
			return map[string]interface{}{"ok": false, "error": "indice invalido"}
		}
		e.stopPlaybackLocked()
		chosen, ok := e.jumpQueueLocked(idx)
		if !ok {
			e.mu.Unlock()
			return map[string]interface{}{"ok": false, "error": "indice invalido"}
		}
		e.mu.Unlock()
		if len(chosen.AudioStreams) == 0 {
			ctx, cancel := context.WithTimeout(context.Background(), 8*time.Second)
			if meta, mErr := e.jf.GetItemPlaybackMeta(ctx, chosen.ItemID); mErr == nil {
				chosen = metaToQueueTrack(meta, chosen.RequestedBy)
			}
			cancel()
		}
		e.mu.Lock()
		e.current = &chosen
		e.statusNote = "Transmitindo: " + chosen.Title
		e.startCurrentTrackLocked(0, false)
		e.mu.Unlock()
		_ = e.syncPlayerMessage()
		return map[string]interface{}{"ok": true}

	case "queue_remove":
		idx, err := strconv.Atoi(strings.TrimSpace(req.Value))
		e.mu.Lock()
		if err != nil || idx < 0 || idx >= len(e.queue) {
			e.mu.Unlock()
			return map[string]interface{}{"ok": false, "error": "indice invalido"}
		}
		e.queue = append(e.queue[:idx], e.queue[idx+1:]...)
		e.statusNote = "Faixa removida da fila."
		e.mu.Unlock()
		_ = e.syncPlayerMessage()
		return map[string]interface{}{"ok": true}

	case "queue_move_up":
		idx, err := strconv.Atoi(strings.TrimSpace(req.Value))
		e.mu.Lock()
		if err == nil && idx > 0 && idx < len(e.queue) {
			e.queue[idx-1], e.queue[idx] = e.queue[idx], e.queue[idx-1]
		}
		e.mu.Unlock()
		_ = e.syncPlayerMessage()
		return map[string]interface{}{"ok": true}

	case "queue_move_down":
		idx, err := strconv.Atoi(strings.TrimSpace(req.Value))
		e.mu.Lock()
		if err == nil && idx >= 0 && idx < len(e.queue)-1 {
			e.queue[idx], e.queue[idx+1] = e.queue[idx+1], e.queue[idx]
		}
		e.mu.Unlock()
		_ = e.syncPlayerMessage()
		return map[string]interface{}{"ok": true}

	case "queue_clear":
		e.mu.Lock()
		e.queue = nil
		e.queuePage = 1
		e.statusNote = "Fila limpa por " + reqBy
		e.mu.Unlock()
		_ = e.syncPlayerMessage()
		return map[string]interface{}{"ok": true}

	case "queue_page_prev":
		e.mu.Lock()
		if e.queuePage > 1 {
			e.queuePage--
		}
		e.mu.Unlock()
		_ = e.syncPlayerMessage()
		return map[string]interface{}{"ok": true}

	case "queue_page_next":
		e.mu.Lock()
		e.queuePage++
		e.mu.Unlock()
		_ = e.syncPlayerMessage()
		return map[string]interface{}{"ok": true}

	default:
		return map[string]interface{}{"ok": false, "error": "acao nao reconhecida"}
	}
}

func main() {
	port := strings.TrimSpace(os.Getenv("BALBURDIA_CALLBACK_PORT"))
	if port == "" {
		port = "19092"
	}

	engine := newWatchEngine()
	if engine.cfg.TextChannelID != "" {
		go func() {
			time.Sleep(1200 * time.Millisecond)
			if err := engine.syncPlayerMessage(); err != nil {
				log.Printf("[balburdia-watch] Nao foi possivel sincronizar player inicial: %v", err)
			}
		}()
	}

	requireToken := func(r *http.Request) bool {
		if engine.pluginToken == "" {
			return false
		}
		provided := r.Header.Get("X-Balburdia-Plugin-Token")
		return subtle.ConstantTimeCompare([]byte(provided), []byte(engine.pluginToken)) == 1
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/health", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{
			"status":  "ok",
			"plugin":  engine.pluginID,
			"version": pluginVersion,
		})
	})

	mux.HandleFunc("/config", func(w http.ResponseWriter, r *http.Request) {
		if !requireToken(r) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		raw, err := io.ReadAll(io.LimitReader(r.Body, 256<<10))
		if err != nil {
			http.Error(w, "invalid body", http.StatusBadRequest)
			return
		}
		engine.applyConfigRaw(raw)
		if err := engine.syncPlayerMessage(); err != nil {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusInternalServerError)
			_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": false, "error": err.Error()})
			return
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]interface{}{"ok": true})
	})

	mux.HandleFunc("/event", func(w http.ResponseWriter, r *http.Request) {
		if !requireToken(r) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var ev ChatEventPayload
		if err := json.NewDecoder(r.Body).Decode(&ev); err != nil {
			http.Error(w, "invalid payload", http.StatusBadRequest)
			return
		}
		go engine.handleChatEvent(ev)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(map[string]bool{"ok": true})
	})

	mux.HandleFunc("/interact", func(w http.ResponseWriter, r *http.Request) {
		if !requireToken(r) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		var req InteractRequest
		if err := json.NewDecoder(r.Body).Decode(&req); err != nil {
			http.Error(w, "invalid payload", http.StatusBadRequest)
			return
		}
		resp := engine.handleInteract(req)
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(resp)
	})

	mux.HandleFunc("/poster", func(w http.ResponseWriter, r *http.Request) {
		if !requireToken(r) {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if r.Method != http.MethodGet && r.Method != http.MethodHead {
			http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
			return
		}
		itemID := strings.TrimSpace(r.URL.Query().Get("item_id"))
		if !isValidJellyfinItemID(itemID) {
			http.Error(w, "invalid item_id", http.StatusBadRequest)
			return
		}
		ctx, cancel := context.WithTimeout(r.Context(), 10*time.Second)
		defer cancel()
		data, contentType, err := engine.jf.FetchPoster(ctx, itemID)
		if err != nil {
			http.Error(w, "poster unavailable", http.StatusBadGateway)
			return
		}
		w.Header().Set("Content-Type", contentType)
		w.Header().Set("X-Content-Type-Options", "nosniff")
		w.Header().Set("Cache-Control", "private, max-age=3600")
		w.Header().Set("Content-Length", strconv.Itoa(len(data)))
		if r.Method == http.MethodGet {
			_, _ = w.Write(data)
		}
	})

	addr := "127.0.0.1:" + port
	log.Printf("[balburdia-watch] Plugin v%s pronto em http://%s (canal configurado: %q)", pluginVersion, addr, engine.cfg.TextChannelID)
	if err := http.ListenAndServe(addr, mux); err != nil {
		log.Fatalf("[balburdia-watch] Erro fatal HTTP: %v", err)
	}
}

