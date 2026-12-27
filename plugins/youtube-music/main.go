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
	"math/rand"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	pluginVersion    = "0.3.5"
	ageRestrictedMsg = "Este video tem restricao de idade no YouTube. Configure o cookies.txt de uma conta +18 nas configuracoes do plugin."
)

var (
	ytdlpRuntimeMu    sync.Mutex
	ytdlpRuntimeCache = make(map[string][]string)
)

func buildYTDLPRuntimeFlags(helpText string, hasDeno, hasNode bool) []string {
	if !hasDeno && !hasNode {
		return nil
	}
	var flags []string
	if strings.Contains(helpText, "--js-runtimes") {
		if hasDeno {
			flags = append(flags, "--js-runtimes", "deno")
		}
		if hasNode {
			flags = append(flags, "--js-runtimes", "node")
		}
	}
	if len(flags) > 0 && strings.Contains(helpText, "--remote-components") {
		flags = append(flags, "--remote-components", "ejs:github")
	}
	return flags
}

func detectYTDLPRuntimeFlags(ytdlpPath string) []string {
	cleanPath := strings.TrimSpace(ytdlpPath)
	if cleanPath == "" {
		return nil
	}

	ytdlpRuntimeMu.Lock()
	if cached, ok := ytdlpRuntimeCache[cleanPath]; ok {
		out := make([]string, len(cached))
		copy(out, cached)
		ytdlpRuntimeMu.Unlock()
		return out
	}
	ytdlpRuntimeMu.Unlock()

	_, denoErr := exec.LookPath("deno")
	_, nodeErr := exec.LookPath("node")
	hasDeno := denoErr == nil
	hasNode := nodeErr == nil

	var flags []string
	if hasDeno || hasNode {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		helpOut, _ := exec.CommandContext(ctx, cleanPath, "--help").CombinedOutput()
		flags = buildYTDLPRuntimeFlags(string(helpOut), hasDeno, hasNode)
	}

	ytdlpRuntimeMu.Lock()
	if existing, ok := ytdlpRuntimeCache[cleanPath]; ok {
		out := make([]string, len(existing))
		copy(out, existing)
		ytdlpRuntimeMu.Unlock()
		return out
	}
	cachedCopy := make([]string, len(flags))
	copy(cachedCopy, flags)
	ytdlpRuntimeCache[cleanPath] = cachedCopy
	ytdlpRuntimeMu.Unlock()

	if len(flags) > 0 {
		log.Printf("[youtube-music] [yt-dlp] Runtime flags: %s", strings.Join(flags, " "))
	}

	out := make([]string, len(flags))
	copy(out, flags)
	return out
}

func normalizeCookiesContent(raw string) string {
	clean := strings.TrimPrefix(raw, "\uFEFF")
	clean = strings.ReplaceAll(clean, "\r\n", "\n")
	clean = strings.ReplaceAll(clean, "\r", "\n")
	clean = strings.TrimLeft(clean, "\n")
	if strings.TrimSpace(clean) == "" {
		return ""
	}
	if !strings.HasSuffix(clean, "\n") {
		clean += "\n"
	}
	return clean
}

func hasCookiesFile(path string) bool {
	if strings.TrimSpace(path) == "" {
		return false
	}
	info, err := os.Stat(path)
	return err == nil && !info.IsDir() && info.Size() > 0
}

func isYouTubeAgeRestrictedError(errText string) bool {
	lower := strings.ToLower(errText)
	if strings.Contains(lower, "confirm your age") || strings.Contains(lower, "age-restricted") {
		return true
	}
	return strings.Contains(lower, "sign in") && strings.Contains(lower, "age")
}

type PluginConfig struct {
	TextChannelID        string `json:"text_channel_id"`
	BotName              string `json:"bot_name"`
	BotAvatarURL         string `json:"bot_avatar_url"`
	AutoDeleteRequests   bool   `json:"auto_delete_requests"`
	DefaultVolume        int    `json:"default_volume"`
	MaxPlaylistItems     int    `json:"max_playlist_items"`
	IdleTimeoutSeconds   int    `json:"idle_timeout_seconds"`
	EnableVideoStreaming bool   `json:"enable_video_streaming"`
	VideoQuality         string `json:"video_quality"`
	EnableAudioTracks    bool   `json:"enable_audio_tracks"`
	EnableSubtitles      bool   `json:"enable_subtitles"`
	YouTubeCookies       string `json:"youtube_cookies"`
}

type PersistedState struct {
	PlayerChannelID string `json:"player_channel_id"`
	PlayerMessageID string `json:"player_message_id"`
}

type QueueTrack struct {
	Title         string `json:"title"`
	Artist        string `json:"artist"`
	DurationSec   int    `json:"duration_sec"`
	DurationLabel string `json:"duration_label"`
	Thumbnail     string `json:"thumbnail"`
	URL           string `json:"url"`
	RequestedBy   string `json:"requested_by"`
	Source        string `json:"source,omitempty"`
	SearchQuery   string `json:"search_query,omitempty"`
	DirectAudio   bool   `json:"direct_audio,omitempty"`
	SourceTrackID string `json:"-"`
	CoverFallback bool   `json:"-"`
}

type BotCardQueueItem struct {
	Index         int    `json:"index"`
	Title         string `json:"title"`
	Artist        string `json:"artist"`
	DurationLabel string `json:"duration_label"`
	Thumbnail     string `json:"thumbnail,omitempty"`
	URL           string `json:"url,omitempty"`
	RequestedBy   string `json:"requested_by,omitempty"`
}

type BotCardPayload struct {
	PluginID          string             `json:"plugin_id"`
	Kind              string             `json:"kind"`
	Title             string             `json:"title"`
	Subtitle          string             `json:"subtitle"`
	AccentColor       string             `json:"accent_color"`
	VoiceChannelName  string             `json:"voice_channel_name,omitempty"`
	IsPlaying         bool               `json:"is_playing"`
	IsPaused          bool               `json:"is_paused"`
	Shuffle           bool               `json:"shuffle"`
	LoopMode          string             `json:"loop_mode"` // "off" | "track" | "queue"
	Volume            int                `json:"volume"`
	VideoAllowed       bool               `json:"video_allowed"`
	VideoEnabled       bool               `json:"video_enabled"`
	VideoQuality       string             `json:"video_quality,omitempty"`
	AudioTracksAllowed bool               `json:"audio_tracks_allowed,omitempty"`
	SubtitlesAllowed   bool               `json:"subtitles_allowed,omitempty"`
	SelectedAudioLang  string             `json:"selected_audio_lang,omitempty"`
	SelectedSubtitleID string             `json:"selected_subtitle_id,omitempty"`
	AudioTracks        []MediaTrackOption `json:"audio_tracks,omitempty"`
	SubtitleTracks     []MediaTrackOption `json:"subtitle_tracks,omitempty"`
	ElapsedSec         int                `json:"elapsed_sec"`
	DurationSec       int                `json:"duration_sec"`
	PositionUpdatedAt int64              `json:"position_updated_at,omitempty"`
	StatusNote        string             `json:"status_note,omitempty"`
	NowPlaying        *QueueTrack        `json:"now_playing,omitempty"`
	Queue             []BotCardQueueItem `json:"queue"`
	QueuePage         int                `json:"queue_page"`
	QueueTotalPages   int                `json:"queue_total_pages"`
	QueueTotal        int                `json:"queue_total"`
}

type ChatEventPayload struct {
	ChannelID        string `json:"channel_id"`
	MessageID        string `json:"message_id"`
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

type SearchResultItem struct {
	Title         string `json:"title"`
	Artist        string `json:"artist"`
	DurationLabel string `json:"duration_label"`
	DurationSec   int    `json:"duration_sec"`
	Thumbnail     string `json:"thumbnail,omitempty"`
	URL           string `json:"url"`
}

type PlayerEngine struct {
	mu          sync.Mutex
	apiURL      string
	pluginID    string
	pluginToken string
	botToken    string
	botUserID   string
	dataDir     string
	httpClient  *http.Client
	voicePlayer *VoicePlayer

	cfg              PluginConfig
	playerChanID     string
	playerMsgID      string
	voiceChannelID   string
	voiceChannelName string
	current          *QueueTrack
	history          []QueueTrack
	queue            []QueueTrack
	queuePage        int
	isPlaying        bool
	isPaused         bool
	shuffle          bool
	loopMode         string
	volume           int
	videoEnabled     bool
	statusNote       string

	selectedAudioLang  string
	selectedSubtitleID string
	audioTracks        []MediaTrackOption
	subtitleTracks     []MediaTrackOption
	mediaCatalogMu     sync.Mutex
	mediaCatalogCache  map[string]youtubeMediaTrackCatalog

	playbackCancel    context.CancelFunc
	playbackGen       uint64
	elapsedSec        int
	positionUpdatedAt int64
	audioFlowing      bool
	idleTimer         *time.Timer
	idleGen           uint64
	emptyRoomTimer    *time.Timer
	emptyRoomGen      uint64
}

func defaultConfig() PluginConfig {
	return PluginConfig{
		BotName:              "Balburdia Music",
		AutoDeleteRequests:   true,
		DefaultVolume:        70,
		MaxPlaylistItems:     150,
		IdleTimeoutSeconds:   30,
		EnableVideoStreaming: false,
		VideoQuality:         "720p",
	}
}

func newPlayerEngine() *PlayerEngine {
	apiURL := strings.TrimRight(os.Getenv("BALBURDIA_API_URL"), "/")
	if apiURL == "" {
		apiURL = "http://127.0.0.1:8080"
	}
	pluginID := strings.TrimSpace(os.Getenv("BALBURDIA_PLUGIN_ID"))
	if pluginID == "" {
		pluginID = "youtube-music"
	}
	dataDir := strings.TrimSpace(os.Getenv("BALBURDIA_DATA_DIR"))
	if dataDir == "" {
		dataDir = "."
	}
	_ = os.MkdirAll(dataDir, 0755)

	transport := &http.Transport{
		TLSClientConfig: &tls.Config{InsecureSkipVerify: strings.HasPrefix(apiURL, "https://127.0.0.1") || strings.HasPrefix(apiURL, "https://localhost")},
	}

	eng := &PlayerEngine{
		apiURL:      apiURL,
		pluginID:    pluginID,
		pluginToken: os.Getenv("BALBURDIA_PLUGIN_TOKEN"),
		botToken:    os.Getenv("BALBURDIA_BOT_TOKEN"),
		botUserID:   os.Getenv("BALBURDIA_BOT_USER_ID"),
		dataDir:     dataDir,
		httpClient:  &http.Client{Timeout: 8 * time.Second, Transport: transport},
		cfg:               defaultConfig(),
		loopMode:          "off",
		volume:            70,
		queuePage:         1,
		mediaCatalogCache: make(map[string]youtubeMediaTrackCatalog),
	}
	eng.voicePlayer = newVoicePlayer(
		apiURL,
		eng.botToken,
		eng.botUserID,
		eng.cookiesFilePath,
		eng.findYTDLP,
		eng.handleRoomOccupancyChange,
	)

	if rawCfg := strings.TrimSpace(os.Getenv("BALBURDIA_CONFIG_JSON")); rawCfg != "" && rawCfg != "{}" {
		eng.applyConfigRaw([]byte(rawCfg))
	}
	eng.loadState()
	return eng
}

func (e *PlayerEngine) stateFilePath() string {
	return filepath.Join(e.dataDir, "state.json")
}

func (e *PlayerEngine) cookiesFilePath() string {
	return filepath.Join(e.dataDir, "cookies.txt")
}

func (e *PlayerEngine) loadState() {
	data, err := os.ReadFile(e.stateFilePath())
	if err != nil {
		return
	}
	var st PersistedState
	if json.Unmarshal(data, &st) == nil {
		e.playerChanID = strings.TrimSpace(st.PlayerChannelID)
		e.playerMsgID = strings.TrimSpace(st.PlayerMessageID)
	}
}

func (e *PlayerEngine) saveStateLocked() {
	data, err := json.MarshalIndent(PersistedState{
		PlayerChannelID: e.playerChanID,
		PlayerMessageID: e.playerMsgID,
	}, "", "  ")
	if err == nil {
		_ = os.WriteFile(e.stateFilePath(), data, 0600)
	}
}

func (e *PlayerEngine) applyConfigRaw(raw []byte) {
	var m map[string]interface{}
	if err := json.Unmarshal(raw, &m); err != nil {
		return
	}
	cfg := defaultConfig()
	if v, ok := m["text_channel_id"].(string); ok {
		cfg.TextChannelID = strings.TrimSpace(v)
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
	}
	if v, ok := m["max_playlist_items"].(float64); ok && v >= 1 && v <= 500 {
		cfg.MaxPlaylistItems = int(v)
	}
	if v, ok := m["idle_timeout_seconds"].(float64); ok && v >= 5 && v <= 3600 {
		cfg.IdleTimeoutSeconds = int(v)
	}
	if v, ok := m["enable_video_streaming"].(bool); ok {
		cfg.EnableVideoStreaming = v
	}
	if v, ok := m["video_quality"].(string); ok {
		normQual, _ := resolveVideoQualityProfile(v)
		cfg.VideoQuality = normQual
	}
	if v, ok := m["enable_audio_tracks"].(bool); ok {
		cfg.EnableAudioTracks = v
	}
	if v, ok := m["enable_subtitles"].(bool); ok {
		cfg.EnableSubtitles = v
	}
	if v, ok := m["youtube_cookies"].(string); ok {
		cfg.YouTubeCookies = v
	}

	e.mu.Lock()
	oldChan := e.cfg.TextChannelID
	oldAudioAllowed := e.cfg.EnableAudioTracks
	oldSubsAllowed := e.cfg.EnableSubtitles
	e.cfg = cfg
	videoTurnedOffByConfig := false
	needFallbackRestart := false
	fallbackSec := 0
	fallbackNote := ""
	if !cfg.EnableVideoStreaming && e.videoEnabled {
		e.videoEnabled = false
		videoTurnedOffByConfig = true
		if e.current != nil && e.voiceChannelID != "" {
			fallbackSec = e.snapshotCurrentElapsedLocked()
			if !e.isPaused {
				needFallbackRestart = true
				fallbackNote = "Transmissao de video desativada nas configuracoes - tocando somente audio."
			} else {
				e.elapsedSec = fallbackSec
			}
		}
	}
	if !cfg.EnableAudioTracks && e.selectedAudioLang != "" {
		e.selectedAudioLang = ""
		if e.current != nil && e.voiceChannelID != "" {
			fallbackSec = e.snapshotCurrentElapsedLocked()
			if !e.isPaused {
				needFallbackRestart = true
				if fallbackNote == "" {
					fallbackNote = "Selecao de faixa de audio desativada nas configuracoes - voltando ao audio padrao."
				}
			} else {
				e.elapsedSec = fallbackSec
			}
		}
	}
	if !cfg.EnableAudioTracks {
		e.audioTracks = nil
	}
	if !cfg.EnableSubtitles && e.selectedSubtitleID != "" {
		e.selectedSubtitleID = ""
		if e.current != nil && e.voiceChannelID != "" && e.cfg.EnableVideoStreaming && e.videoEnabled {
			fallbackSec = e.snapshotCurrentElapsedLocked()
			if !e.isPaused {
				needFallbackRestart = true
				if fallbackNote == "" {
					fallbackNote = "Legendas desativadas nas configuracoes - seguindo sem legenda."
				}
			} else {
				e.elapsedSec = fallbackSec
			}
		}
	}
	if !cfg.EnableSubtitles {
		e.subtitleTracks = nil
	}
	if e.volume == 0 || !e.isPlaying {
		e.volume = cfg.DefaultVolume
	}
	if cfg.TextChannelID != oldChan && cfg.TextChannelID != "" {
		if e.playerChanID != cfg.TextChannelID {
			e.playerMsgID = ""
		}
	}
	if needFallbackRestart {
		e.statusNote = fallbackNote
		e.startCurrentTrackLocked(fallbackSec)
	}
	shouldInspectNow := ((cfg.EnableAudioTracks && !oldAudioAllowed) || (cfg.EnableSubtitles && !oldSubsAllowed)) &&
		e.current != nil && isYouTubeTarget(e.current.URL)
	inspectGen := e.playbackGen
	inspectURL := ""
	if shouldInspectNow {
		inspectURL = e.current.URL
	}
	curVol := e.volume
	e.mu.Unlock()
	if e.voicePlayer != nil {
		e.voicePlayer.SetVolume(curVol)
		if videoTurnedOffByConfig && !needFallbackRestart {
			go e.voicePlayer.DisableVideoTrack()
		}
	}
	if shouldInspectNow && inspectURL != "" {
		go e.inspectTrackMediaAsync(context.Background(), inspectGen, inspectURL)
	}

	if normCookies := normalizeCookiesContent(cfg.YouTubeCookies); normCookies != "" {
		_ = os.WriteFile(e.cookiesFilePath(), []byte(normCookies), 0600)
	} else {
		_ = os.Remove(e.cookiesFilePath())
	}
}

func formatDuration(sec int) string {
	if sec <= 0 {
		return "00:00"
	}
	h := sec / 3600
	m := (sec % 3600) / 60
	s := sec % 60
	if h > 0 {
		return fmt.Sprintf("%d:%02d:%02d", h, m, s)
	}
	return fmt.Sprintf("%02d:%02d", m, s)
}

func (e *PlayerEngine) buildCardJSONLocked() string {
	const pageSize = 5
	total := len(e.queue)
	totalPages := 1
	if total > 0 {
		totalPages = (total + pageSize - 1) / pageSize
	}
	if e.queuePage < 1 {
		e.queuePage = 1
	}
	if e.queuePage > totalPages {
		e.queuePage = totalPages
	}
	start := (e.queuePage - 1) * pageSize
	end := start + pageSize
	if end > total {
		end = total
	}
	visibleQueue := make([]BotCardQueueItem, 0, max(0, end-start))
	for i := start; i < end; i++ {
		tr := e.queue[i]
		visibleQueue = append(visibleQueue, BotCardQueueItem{
			Index:         i,
			Title:         tr.Title,
			Artist:        tr.Artist,
			DurationLabel: tr.DurationLabel,
			Thumbnail:     tr.Thumbnail,
			URL:           tr.URL,
			RequestedBy:   tr.RequestedBy,
		})
	}

	voiceLabel := e.voiceChannelName
	if voiceLabel == "" && e.voiceChannelID != "" {
		voiceLabel = e.voiceChannelID
	}

	durationSec := 0
	if e.current != nil {
		durationSec = e.current.DurationSec
	}
	posUpdatedAt := int64(0)
	if e.current != nil && e.audioFlowing && e.isPlaying && !e.isPaused {
		posUpdatedAt = e.positionUpdatedAt
	}

	card := BotCardPayload{
		PluginID:           e.pluginID,
		Kind:               "music_player",
		Title:              "Music Player",
		Subtitle:           "Entre em um canal de voz e envie o nome ou link (YouTube, Spotify, Deezer, Apple Music, SoundCloud, Bandcamp ou stream direto).",
		AccentColor:        "#5865f2",
		VoiceChannelName:   voiceLabel,
		IsPlaying:          e.isPlaying,
		IsPaused:           e.isPaused,
		Shuffle:            e.shuffle,
		LoopMode:           e.loopMode,
		Volume:             e.volume,
		VideoAllowed:       e.cfg.EnableVideoStreaming,
		VideoEnabled:       e.cfg.EnableVideoStreaming && e.videoEnabled,
		VideoQuality:       e.cfg.VideoQuality,
		AudioTracksAllowed: e.cfg.EnableAudioTracks,
		SubtitlesAllowed:   e.cfg.EnableSubtitles,
		SelectedAudioLang:  e.selectedAudioLang,
		SelectedSubtitleID: e.selectedSubtitleID,
		AudioTracks:        e.audioTracks,
		SubtitleTracks:     e.subtitleTracks,
		ElapsedSec:         e.elapsedSec,
		DurationSec:        durationSec,
		PositionUpdatedAt:  posUpdatedAt,
		StatusNote:         e.statusNote,
		NowPlaying:         e.current,
		Queue:              visibleQueue,
		QueuePage:          e.queuePage,
		QueueTotalPages:    totalPages,
		QueueTotal:         total,
	}
	b, _ := json.Marshal(card)
	return string(b)
}

func (e *PlayerEngine) syncPlayerMessage() error {
	e.mu.Lock()
	channelID := e.cfg.TextChannelID
	if channelID == "" {
		e.mu.Unlock()
		return nil
	}
	msgID := e.playerMsgID
	sameChannel := e.playerChanID == channelID
	cardJSON := e.buildCardJSONLocked()
	e.mu.Unlock()

	if msgID != "" && sameChannel {
		updated, status, err := e.updateMessage(msgID, "Music Player", cardJSON)
		if err == nil && updated {
			return nil
		}
		if status != http.StatusNotFound && err != nil {
			log.Printf("[youtube-music] Aviso ao editar card (%d): %v", status, err)
		}
	}

	newID, err := e.postMessage(channelID, "Music Player", cardJSON)
	if err != nil {
		return err
	}

	e.mu.Lock()
	e.playerChanID = channelID
	e.playerMsgID = newID
	e.saveStateLocked()
	e.mu.Unlock()
	return nil
}

func (e *PlayerEngine) postMessage(channelID, content, botCard string) (string, error) {
	bodyBytes, _ := json.Marshal(map[string]interface{}{
		"content":  content,
		"bot_card": botCard,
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

	raw, _ := io.ReadAll(resp.Body)
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("POST /api/messages status %d: %s", resp.StatusCode, strings.TrimSpace(string(raw)))
	}
	var parsed struct {
		ID string `json:"id"`
	}
	_ = json.Unmarshal(raw, &parsed)
	return parsed.ID, nil
}

func (e *PlayerEngine) updateMessage(messageID, content, botCard string) (bool, int, error) {
	bodyBytes, _ := json.Marshal(map[string]interface{}{
		"id":       messageID,
		"content":  content,
		"bot_card": botCard,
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
	raw, _ := io.ReadAll(resp.Body)
	return false, resp.StatusCode, fmt.Errorf("%s", strings.TrimSpace(string(raw)))
}

func (e *PlayerEngine) deleteMessage(messageID string) {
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

func (e *PlayerEngine) findYTDLP() string {
	binName := "yt-dlp"
	if runtime.GOOS == "windows" {
		binName = "yt-dlp.exe"
	}
	localBin := filepath.Join(e.dataDir, "bin", binName)
	if info, err := os.Stat(localBin); err == nil && !info.IsDir() {
		return localBin
	}
	if p, err := exec.LookPath("yt-dlp"); err == nil {
		return p
	}
	return ""
}

// isStandaloneYouTubePlaylistID returns true for playlist prefixes that resolve
// cleanly via /playlist?list=<id> (PL, OLAK, UU, etc.), and false for Mix/Radio IDs
// (RD, UL, TL) which must stay on /watch?v=...&list=... for yt-dlp to expand them.
func isStandaloneYouTubePlaylistID(listID string) bool {
	trimmed := strings.TrimSpace(listID)
	if trimmed == "" {
		return false
	}
	upper := strings.ToUpper(trimmed)
	for _, mixPrefix := range []string{"RD", "UL", "TL"} {
		if strings.HasPrefix(upper, mixPrefix) {
			return false
		}
	}
	for _, realPrefix := range []string{"PL", "OLAK", "UU", "FL", "LL", "EC", "EL", "CL"} {
		if strings.HasPrefix(upper, realPrefix) {
			return true
		}
	}
	return false
}

// classifyYouTubeTarget normalizes a user prompt or URL and determines whether yt-dlp
// should expand a playlist/mix (any link with list= or /playlist) or a single track.
func classifyYouTubeTarget(raw string) (target string, isURL bool, isExplicitPlaylist bool, listID string) {
	trimmed := strings.TrimSpace(raw)
	lowerTrimmed := strings.ToLower(trimmed)
	isURL = strings.HasPrefix(lowerTrimmed, "http://") || strings.HasPrefix(lowerTrimmed, "https://")
	if !isURL {
		return "ytsearch1:" + trimmed, false, false, ""
	}

	target = trimmed
	parsedURL, parseErr := url.Parse(trimmed)
	if parseErr != nil {
		return target, true, false, ""
	}

	q := parsedURL.Query()
	lowerHost := strings.ToLower(parsedURL.Hostname())
	lowerPath := strings.ToLower(parsedURL.Path)
	isYouTubeHost := strings.Contains(lowerHost, "youtube.com") || strings.Contains(lowerHost, "youtu.be")
	hasPlaylistPath := strings.Contains(lowerPath, "/playlist")
	listID = strings.TrimSpace(q.Get("list"))
	hasListParam := listID != ""
	isExplicitPlaylist = hasPlaylistPath || hasListParam || isSoundCloudOrBandcampPlaylist(trimmed)

	if isExplicitPlaylist && isYouTubeHost && hasListParam {
		if isStandaloneYouTubePlaylistID(listID) {
			target = "https://www.youtube.com/playlist?list=" + url.QueryEscape(listID)
		} else {
			target = trimmed
		}
	} else if !isExplicitPlaylist && isYouTubeHost {
		q.Del("list")
		q.Del("index")
		q.Del("start_radio")
		q.Del("pp")
		parsedURL.RawQuery = q.Encode()
		target = parsedURL.String()
	}

	return target, true, isExplicitPlaylist, listID
}

func (e *PlayerEngine) resolveTracks(query, requestedBy string, maxItems int) ([]QueueTrack, error) {
	trimmed := strings.TrimSpace(query)
	if trimmed == "" {
		return nil, fmt.Errorf("consulta vazia")
	}

	multiTracks, handled, effectiveSource, expandedURL, multiErr := resolveTrackViaMultiSource(trimmed, requestedBy, maxItems)
	if handled {
		return multiTracks, multiErr
	}
	trimmed = expandedURL

	ytdlpPath := e.findYTDLP()
	if ytdlpPath == "" {
		return nil, fmt.Errorf("yt-dlp nao encontrado no servidor")
	}

	target, isURL, isExplicitPlaylist, listID := classifyYouTubeTarget(trimmed)
	isYT := isYouTubeTarget(target)
	trackSource := effectiveSource
	if trackSource == "" && isYT {
		trackSource = sourceYouTube
	}

	cookiesPath := e.cookiesFilePath()
	cookiesActive := isYT && hasCookiesFile(cookiesPath)
	runtimeFlags := detectYTDLPRuntimeFlags(ytdlpPath)

	runResolve := func(extraArgs ...string) ([]byte, string, error) {
		args := []string{
			"--dump-single-json",
			"--no-warnings",
		}
		if isExplicitPlaylist {
			log.Printf("[youtube-music] [resolve] Playlist/Mix detectado (list=%s, max=%d)", listID, max(1, maxItems))
			args = append(args, "--yes-playlist", "--flat-playlist", "--playlist-end", strconv.Itoa(max(1, maxItems)))
		} else if isURL {
			args = append(args, "--no-playlist", "--playlist-items", "1", "-f", "bestaudio[ext=webm]/bestaudio/best", "--ignore-no-formats-error")
		} else {
			args = append(args, "--flat-playlist", "--playlist-end", strconv.Itoa(max(1, maxItems)))
		}
		args = append(args, runtimeFlags...)
		args = append(args, extraArgs...)
		if cookiesActive {
			args = append(args, "--cookies", cookiesPath)
		}
		args = append(args, target)

		var stderrBuf bytes.Buffer
		cmd := exec.Command(ytdlpPath, args...)
		cmd.Stderr = &stderrBuf
		cmdOut, cmdErr := cmd.Output()
		return cmdOut, strings.TrimSpace(stderrBuf.String()), cmdErr
	}

	out, errText, err := runResolve()
	if err != nil && isYT && cookiesActive {
		out2, errText2, err2 := runResolve("--extractor-args", "youtube:player_client=web_safari,web,mweb")
		if err2 == nil {
			out, errText, err = out2, errText2, nil
		} else {
			errText = errText + " " + errText2
		}
	}
	if err != nil {
		if isYouTubeAgeRestrictedError(errText) {
			return nil, fmt.Errorf(ageRestrictedMsg)
		}
		if len(errText) > 220 {
			errText = errText[:220] + "..."
		}
		if errText != "" {
			log.Printf("[youtube-music] [resolve] Erro yt-dlp (%s): %v | stderr: %s", target, err, errText)
			return nil, fmt.Errorf("falha ao consultar yt-dlp: %w (%s)", err, errText)
		}
		log.Printf("[youtube-music] [resolve] Erro yt-dlp (%s): %v", target, err)
		return nil, fmt.Errorf("falha ao consultar yt-dlp: %w", err)
	}

	type rawThumb struct {
		URL string `json:"url"`
	}
	type rawEntry struct {
		ID         string     `json:"id"`
		Title      string     `json:"title"`
		Uploader   string     `json:"uploader"`
		Channel    string     `json:"channel"`
		Duration   float64    `json:"duration"`
		WebpageURL string     `json:"webpage_url"`
		URL        string     `json:"url"`
		Thumbnail  string     `json:"thumbnail"`
		Thumbnails []rawThumb `json:"thumbnails"`
	}
	type rawDump struct {
		ID         string     `json:"id"`
		Title      string     `json:"title"`
		Uploader   string     `json:"uploader"`
		Channel    string     `json:"channel"`
		Duration   float64    `json:"duration"`
		WebpageURL string     `json:"webpage_url"`
		Thumbnail  string     `json:"thumbnail"`
		Thumbnails []rawThumb `json:"thumbnails"`
		Entries    []rawEntry `json:"entries"`
	}

	var parsed rawDump
	if err := json.Unmarshal(out, &parsed); err != nil {
		return nil, err
	}

	pickThumb := func(id, finalURL, direct string, thumbs []rawThumb) string {
		if t := strings.TrimSpace(direct); t != "" {
			return t
		}
		for i := len(thumbs) - 1; i >= 0; i-- {
			if u := strings.TrimSpace(thumbs[i].URL); u != "" {
				return u
			}
		}
		lowerURL := strings.ToLower(finalURL)
		if id != "" && (strings.Contains(lowerURL, "youtube.com") || strings.Contains(lowerURL, "youtu.be")) {
			return "https://i.ytimg.com/vi/" + id + "/hqdefault.jpg"
		}
		return ""
	}

	toTrack := func(id, title, uploader, channel, webpageURL, rawURL, thumb string, thumbs []rawThumb, dur float64) QueueTrack {
		artist := strings.TrimSpace(channel)
		if artist == "" {
			artist = strings.TrimSpace(uploader)
		}
		if artist == "" {
			artist = "YouTube"
		}
		finalURL := strings.TrimSpace(webpageURL)
		if finalURL == "" {
			finalURL = strings.TrimSpace(rawURL)
		}
		if finalURL != "" && !strings.HasPrefix(finalURL, "http") && id != "" {
			finalURL = "https://www.youtube.com/watch?v=" + id
		}
		durInt := int(dur)
		return QueueTrack{
			Title:         strings.TrimSpace(title),
			Artist:        artist,
			DurationSec:   durInt,
			DurationLabel: formatDuration(durInt),
			Thumbnail:     pickThumb(id, finalURL, thumb, thumbs),
			URL:           finalURL,
			RequestedBy:   requestedBy,
			Source:        trackSource,
		}
	}

	if len(parsed.Entries) > 0 {
		effectiveMax := maxItems
		if isURL && !isExplicitPlaylist {
			effectiveMax = 1
		}
		tracks := make([]QueueTrack, 0, len(parsed.Entries))
		for _, ent := range parsed.Entries {
			if strings.TrimSpace(ent.Title) == "" || ent.Title == "[Deleted video]" || ent.Title == "[Private video]" || ent.Title == "[Unavailable video]" {
				continue
			}
			tracks = append(tracks, toTrack(ent.ID, ent.Title, ent.Uploader, ent.Channel, ent.WebpageURL, ent.URL, ent.Thumbnail, ent.Thumbnails, ent.Duration))
			if len(tracks) >= effectiveMax {
				break
			}
		}
		if len(tracks) == 0 {
			return nil, fmt.Errorf("nenhuma faixa disponivel encontrada")
		}
		return tracks, nil
	}

	if strings.TrimSpace(parsed.Title) == "" {
		return nil, fmt.Errorf("nao foi possivel extrair dados da faixa")
	}
	return []QueueTrack{
		toTrack(parsed.ID, parsed.Title, parsed.Uploader, parsed.Channel, parsed.WebpageURL, target, parsed.Thumbnail, parsed.Thumbnails, parsed.Duration),
	}, nil
}

func (e *PlayerEngine) resolveLazyTrackMatch(ctx context.Context, track QueueTrack) (QueueTrack, error) {
	query := strings.TrimSpace(track.SearchQuery)
	if query == "" {
		query = buildLazySearchQuery(track.Title, track.Artist)
	}
	if query == "" {
		return track, fmt.Errorf("faixa sem metadados para busca no YouTube")
	}

	ytdlpPath := e.findYTDLP()
	if ytdlpPath == "" {
		return track, fmt.Errorf("yt-dlp nao encontrado no servidor")
	}

	target := "ytsearch5:" + query
	cookiesPath := e.cookiesFilePath()
	cookiesActive := hasCookiesFile(cookiesPath)
	runtimeFlags := detectYTDLPRuntimeFlags(ytdlpPath)

	runSearch := func(extraArgs ...string) ([]byte, string, error) {
		args := []string{"--flat-playlist", "--dump-single-json", "--no-warnings", "--playlist-end", "5"}
		args = append(args, runtimeFlags...)
		args = append(args, extraArgs...)
		if cookiesActive {
			args = append(args, "--cookies", cookiesPath)
		}
		args = append(args, target)
		var stderrBuf bytes.Buffer
		cmd := exec.CommandContext(ctx, ytdlpPath, args...)
		cmd.Stderr = &stderrBuf
		cmdOut, cmdErr := cmd.Output()
		return cmdOut, strings.TrimSpace(stderrBuf.String()), cmdErr
	}

	out, errText, err := runSearch()
	if err != nil && cookiesActive && ctx.Err() == nil {
		out2, errText2, err2 := runSearch("--extractor-args", "youtube:player_client=web_safari,web,mweb")
		if err2 == nil {
			out, errText, err = out2, errText2, nil
		} else {
			errText = errText + " " + errText2
		}
	}
	if err != nil {
		if ctx.Err() != nil {
			return track, ctx.Err()
		}
		if isYouTubeAgeRestrictedError(errText) {
			return track, fmt.Errorf(ageRestrictedMsg)
		}
		return track, fmt.Errorf("nao foi possivel localizar %q no YouTube: %w", track.Title, err)
	}

	var parsed struct {
		Entries []struct {
			ID         string  `json:"id"`
			Title      string  `json:"title"`
			Uploader   string  `json:"uploader"`
			Channel    string  `json:"channel"`
			Duration   float64 `json:"duration"`
			WebpageURL string  `json:"webpage_url"`
			URL        string  `json:"url"`
			Thumbnail  string  `json:"thumbnail"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(out, &parsed); err != nil {
		return track, err
	}

	candidates := make([]ytSearchCandidate, 0, len(parsed.Entries))
	for _, ent := range parsed.Entries {
		if strings.TrimSpace(ent.Title) == "" {
			continue
		}
		u := strings.TrimSpace(ent.WebpageURL)
		if u == "" {
			u = strings.TrimSpace(ent.URL)
		}
		if u != "" && !strings.HasPrefix(u, "http") && ent.ID != "" {
			u = "https://www.youtube.com/watch?v=" + ent.ID
		}
		if u == "" {
			continue
		}
		candidates = append(candidates, ytSearchCandidate{
			ID:          ent.ID,
			Title:       ent.Title,
			Channel:     ent.Channel,
			Uploader:    ent.Uploader,
			DurationSec: int(ent.Duration),
			URL:         u,
			Thumbnail:   ent.Thumbnail,
		})
	}

	best, ok := pickBestYouTubeCandidate(track, candidates)
	if !ok {
		return track, fmt.Errorf("nenhuma correspondencia encontrada no YouTube para %q", track.Title)
	}

	resolved := track
	resolved.URL = best.URL
	if resolved.DurationSec <= 0 && best.DurationSec > 0 {
		resolved.DurationSec = best.DurationSec
		resolved.DurationLabel = formatDuration(best.DurationSec)
	}
	if resolved.Thumbnail == "" || resolved.CoverFallback {
		if resolved.Source == sourceSpotify && resolved.SourceTrackID != "" {
			if spThumb := fetchSpotifyTrackThumbnail(resolved.SourceTrackID); spThumb != "" {
				resolved.Thumbnail = spThumb
				resolved.CoverFallback = false
			}
		}
		if resolved.Thumbnail == "" || resolved.CoverFallback {
			ytThumb := strings.TrimSpace(best.Thumbnail)
			if ytThumb == "" && best.ID != "" {
				ytThumb = "https://i.ytimg.com/vi/" + best.ID + "/hqdefault.jpg"
			}
			if ytThumb != "" {
				resolved.Thumbnail = ytThumb
				resolved.CoverFallback = false
			}
		}
	}
	log.Printf("[youtube-music] [match] %s %q -> %q (%s)", resolved.Source, resolved.Title, best.Title, best.URL)
	return resolved, nil
}

func (e *PlayerEngine) enrichSpotifyPlaylistThumbnails(trackIDs []string) {
	if len(trackIDs) == 0 {
		return
	}
	seen := make(map[string]bool, len(trackIDs))
	unique := make([]string, 0, len(trackIDs))
	for _, id := range trackIDs {
		clean := strings.TrimSpace(id)
		if clean == "" || seen[clean] {
			continue
		}
		seen[clean] = true
		unique = append(unique, clean)
	}
	if len(unique) == 0 {
		return
	}

	const workers = 4
	jobs := make(chan string, len(unique))
	for _, id := range unique {
		jobs <- id
	}
	close(jobs)

	var wg sync.WaitGroup
	var updatedAny bool
	var stateMu sync.Mutex
	lastSync := time.Time{}

	for w := 0; w < workers && w < len(unique); w++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for id := range jobs {
				thumb := fetchSpotifyTrackThumbnail(id)
				if thumb != "" {
					syncNow := false
					e.mu.Lock()
					if e.current != nil && e.current.SourceTrackID == id && (e.current.Thumbnail == "" || e.current.CoverFallback) {
						e.current.Thumbnail = thumb
						e.current.CoverFallback = false
						syncNow = true
						stateMu.Lock()
						updatedAny = true
						stateMu.Unlock()
					}
					for i := range e.queue {
						if e.queue[i].SourceTrackID == id && (e.queue[i].Thumbnail == "" || e.queue[i].CoverFallback) {
							e.queue[i].Thumbnail = thumb
							e.queue[i].CoverFallback = false
							stateMu.Lock()
							updatedAny = true
							stateMu.Unlock()
							if i < 5 {
								syncNow = true
							}
						}
					}
					e.mu.Unlock()

					if syncNow {
						stateMu.Lock()
						allow := time.Since(lastSync) >= 800*time.Millisecond
						if allow {
							lastSync = time.Now()
						}
						stateMu.Unlock()
						if allow {
							_ = e.syncPlayerMessage()
						}
					}
				}
				time.Sleep(35 * time.Millisecond)
			}
		}()
	}
	wg.Wait()

	stateMu.Lock()
	changed := updatedAny
	stateMu.Unlock()
	if changed {
		_ = e.syncPlayerMessage()
	}
}

func (e *PlayerEngine) prefetchNextTrack(gen uint64) {
	e.mu.Lock()
	if e.playbackGen != gen || len(e.queue) == 0 {
		e.mu.Unlock()
		return
	}
	next := e.queue[0]
	if next.URL != "" || next.SearchQuery == "" {
		e.mu.Unlock()
		return
	}
	e.mu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Second)
	defer cancel()
	resolved, err := e.resolveLazyTrackMatch(ctx, next)
	if err != nil || resolved.URL == "" {
		return
	}

	e.mu.Lock()
	if len(e.queue) > 0 && e.queue[0].URL == "" && e.queue[0].SearchQuery == next.SearchQuery {
		e.queue[0].URL = resolved.URL
		if e.queue[0].DurationSec <= 0 && resolved.DurationSec > 0 {
			e.queue[0].DurationSec = resolved.DurationSec
			e.queue[0].DurationLabel = resolved.DurationLabel
		}
		if (e.queue[0].Thumbnail == "" || e.queue[0].CoverFallback) && resolved.Thumbnail != "" {
			e.queue[0].Thumbnail = resolved.Thumbnail
			e.queue[0].CoverFallback = resolved.CoverFallback
		}
	}
	e.mu.Unlock()
}

func (e *PlayerEngine) searchTracks(query string) ([]SearchResultItem, error) {
	trimmed := strings.TrimSpace(query)
	if trimmed == "" {
		return nil, fmt.Errorf("digite o nome ou link da musica")
	}
	isURL := isHTTPURL(trimmed)
	if isURL {
		multiTracks, handled, _, expandedURL, multiErr := resolveTrackViaMultiSource(trimmed, "", 5)
		if handled {
			if multiErr != nil {
				return nil, multiErr
			}
			items := make([]SearchResultItem, 0, len(multiTracks))
			for _, tr := range multiTracks {
				u := tr.URL
				if u == "" {
					u = tr.SearchQuery
				}
				items = append(items, SearchResultItem{
					Title:         tr.Title,
					Artist:        tr.Artist,
					DurationLabel: tr.DurationLabel,
					DurationSec:   tr.DurationSec,
					Thumbnail:     tr.Thumbnail,
					URL:           u,
				})
				if len(items) >= 5 {
					break
				}
			}
			return items, nil
		}
		trimmed = expandedURL
	}

	ytdlpPath := e.findYTDLP()
	if ytdlpPath == "" {
		return nil, fmt.Errorf("yt-dlp nao encontrado no servidor")
	}

	target := trimmed
	if !isURL {
		target = "ytsearch5:" + trimmed
	}

	isYT := isYouTubeTarget(target)
	cookiesPath := e.cookiesFilePath()
	cookiesActive := isYT && hasCookiesFile(cookiesPath)
	runtimeFlags := detectYTDLPRuntimeFlags(ytdlpPath)

	runSearchCmd := func(extraArgs ...string) ([]byte, string, error) {
		args := []string{"--flat-playlist", "--dump-single-json", "--no-warnings", "--playlist-end", "5"}
		args = append(args, runtimeFlags...)
		args = append(args, extraArgs...)
		if cookiesActive {
			args = append(args, "--cookies", cookiesPath)
		}
		args = append(args, target)
		var stderrBuf bytes.Buffer
		cmd := exec.Command(ytdlpPath, args...)
		cmd.Stderr = &stderrBuf
		cmdOut, cmdErr := cmd.Output()
		return cmdOut, strings.TrimSpace(stderrBuf.String()), cmdErr
	}

	out, errText, err := runSearchCmd()
	if err != nil && isURL && isYT && cookiesActive {
		out2, errText2, err2 := runSearchCmd("--extractor-args", "youtube:player_client=web_safari,web,mweb")
		if err2 == nil {
			out, errText, err = out2, errText2, nil
		} else {
			errText = errText + " " + errText2
		}
	}
	if err != nil {
		if isYouTubeAgeRestrictedError(errText) {
			return nil, fmt.Errorf(ageRestrictedMsg)
		}
		return nil, fmt.Errorf("erro na busca: %w", err)
	}

	var parsed struct {
		ID         string  `json:"id"`
		Title      string  `json:"title"`
		Uploader   string  `json:"uploader"`
		Channel    string  `json:"channel"`
		Duration   float64 `json:"duration"`
		WebpageURL string  `json:"webpage_url"`
		Thumbnail  string  `json:"thumbnail"`
		Entries    []struct {
			ID         string  `json:"id"`
			Title      string  `json:"title"`
			Uploader   string  `json:"uploader"`
			Channel    string  `json:"channel"`
			Duration   float64 `json:"duration"`
			WebpageURL string  `json:"webpage_url"`
			URL        string  `json:"url"`
			Thumbnail  string  `json:"thumbnail"`
		} `json:"entries"`
	}
	if err := json.Unmarshal(out, &parsed); err != nil {
		return nil, err
	}

	results := make([]SearchResultItem, 0, 5)
	if len(parsed.Entries) > 0 {
		for _, ent := range parsed.Entries {
			if strings.TrimSpace(ent.Title) == "" {
				continue
			}
			u := strings.TrimSpace(ent.WebpageURL)
			if u == "" {
				u = strings.TrimSpace(ent.URL)
			}
			if u != "" && !strings.HasPrefix(u, "http") && ent.ID != "" {
				u = "https://www.youtube.com/watch?v=" + ent.ID
			}
			artist := ent.Channel
			if artist == "" {
				artist = ent.Uploader
			}
			results = append(results, SearchResultItem{
				Title:         ent.Title,
				Artist:        artist,
				DurationLabel: formatDuration(int(ent.Duration)),
				DurationSec:   int(ent.Duration),
				Thumbnail:     ent.Thumbnail,
				URL:           u,
			})
		}
	} else if parsed.Title != "" {
		artist := parsed.Channel
		if artist == "" {
			artist = parsed.Uploader
		}
		u := parsed.WebpageURL
		if u == "" {
			u = target
		}
		results = append(results, SearchResultItem{
			Title:         parsed.Title,
			Artist:        artist,
			DurationLabel: formatDuration(int(parsed.Duration)),
			DurationSec:   int(parsed.Duration),
			Thumbnail:     parsed.Thumbnail,
			URL:           u,
		})
	}
	return results, nil
}

func (e *PlayerEngine) getTimeoutSecondsLocked() int {
	secs := e.cfg.IdleTimeoutSeconds
	if secs < 5 {
		secs = 30
	}
	return secs
}

func (e *PlayerEngine) cancelIdleTimerLocked() {
	if e.idleTimer != nil {
		e.idleTimer.Stop()
		e.idleTimer = nil
	}
	e.idleGen++
}

func (e *PlayerEngine) cancelEmptyRoomTimerLocked() {
	if e.emptyRoomTimer != nil {
		e.emptyRoomTimer.Stop()
		e.emptyRoomTimer = nil
	}
	e.emptyRoomGen++
}

func (e *PlayerEngine) scheduleIdleDisconnectLocked() {
	e.cancelIdleTimerLocked()
	secs := e.getTimeoutSecondsLocked()
	e.idleGen++
	gen := e.idleGen
	e.idleTimer = time.AfterFunc(time.Duration(secs)*time.Second, func() {
		e.mu.Lock()
		stillIdle := e.idleGen == gen && e.current == nil && !e.isPlaying && e.voiceChannelID != ""
		if stillIdle {
			e.idleTimer = nil
			e.cancelEmptyRoomTimerLocked()
			e.voiceChannelID = ""
			e.voiceChannelName = ""
			e.statusNote = fmt.Sprintf("Desconectado apos %ds sem musicas na fila.", secs)
		}
		e.mu.Unlock()
		if stillIdle {
			log.Printf("[youtube-music] [voice] Desconectando por inatividade (%ds sem musicas)", secs)
			e.voicePlayer.Disconnect()
			_ = e.syncPlayerMessage()
		}
	})
}

func (e *PlayerEngine) scheduleEmptyRoomDisconnectLocked() {
	if e.emptyRoomTimer != nil {
		return
	}
	secs := e.getTimeoutSecondsLocked()
	e.emptyRoomGen++
	gen := e.emptyRoomGen
	log.Printf("[youtube-music] [voice] Sala vazia - desconectando em %ds", secs)
	e.emptyRoomTimer = time.AfterFunc(time.Duration(secs)*time.Second, func() {
		e.mu.Lock()
		shouldLeave := e.emptyRoomGen == gen && e.voiceChannelID != ""
		if shouldLeave {
			e.emptyRoomTimer = nil
			e.cancelIdleTimerLocked()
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
		}
		e.mu.Unlock()
		if shouldLeave {
			log.Printf("[youtube-music] [voice] Sala permaneceu vazia por %ds - bot desconectado", secs)
			e.voicePlayer.Disconnect()
			_ = e.syncPlayerMessage()
		}
	})
}

func (e *PlayerEngine) snapshotCurrentElapsedLocked() int {
	elapsed := max(0, e.elapsedSec)
	if e.current != nil && e.isPlaying && !e.isPaused && e.audioFlowing && e.positionUpdatedAt > 0 {
		elapsed += int((time.Now().UnixMilli() - e.positionUpdatedAt) / 1000)
		if e.current.DurationSec > 0 && elapsed > e.current.DurationSec {
			elapsed = e.current.DurationSec
		}
	}
	return elapsed
}

func (e *PlayerEngine) stopPlaybackLocked() {
	if e.playbackCancel != nil {
		e.playbackCancel()
		e.playbackCancel = nil
	}
	e.playbackGen++
	e.elapsedSec = 0
	e.positionUpdatedAt = 0
	e.audioFlowing = false
}

func (e *PlayerEngine) startCurrentTrackLocked(startSec int) {
	e.cancelIdleTimerLocked()
	e.stopPlaybackLocked()
	if e.current == nil || e.voiceChannelID == "" {
		return
	}

	ctx, cancel := context.WithCancel(context.Background())
	e.playbackCancel = cancel
	e.playbackGen++
	gen := e.playbackGen
	e.elapsedSec = startSec
	e.positionUpdatedAt = 0
	e.audioFlowing = false
	e.isPlaying = true
	e.isPaused = false

	track := *e.current
	voiceID := e.voiceChannelID
	voiceName := e.voiceChannelName
	vol := e.volume
	wantVideo := e.cfg.EnableVideoStreaming && e.videoEnabled
	videoQuality := e.cfg.VideoQuality

	go e.runPlaybackWorker(ctx, gen, track, voiceID, voiceName, vol, startSec, wantVideo, videoQuality)
}

func (e *PlayerEngine) resetTrackMediaSelectionsLocked() {
	e.selectedAudioLang = ""
	e.selectedSubtitleID = ""
	e.audioTracks = nil
	e.subtitleTracks = nil
}

func (e *PlayerEngine) fetchYouTubeMediaCatalog(ctx context.Context, trackURL string) (youtubeMediaTrackCatalog, error) {
	key := strings.TrimSpace(trackURL)
	if key == "" || !isYouTubeTarget(key) {
		return youtubeMediaTrackCatalog{}, fmt.Errorf("faixa nao e do YouTube")
	}

	e.mediaCatalogMu.Lock()
	if e.mediaCatalogCache == nil {
		e.mediaCatalogCache = make(map[string]youtubeMediaTrackCatalog)
	}
	if cached, ok := e.mediaCatalogCache[key]; ok && time.Now().Before(cached.ExpiresAt) {
		e.mediaCatalogMu.Unlock()
		return cached, nil
	}
	e.mediaCatalogMu.Unlock()

	ytdlpPath := e.findYTDLP()
	if ytdlpPath == "" {
		return youtubeMediaTrackCatalog{}, fmt.Errorf("yt-dlp nao encontrado no servidor")
	}

	cookiesPath := e.cookiesFilePath()
	cookiesActive := hasCookiesFile(cookiesPath)
	runtimeFlags := detectYTDLPRuntimeFlags(ytdlpPath)

	runInspect := func(extraArgs ...string) ([]byte, error) {
		inspectCtx, cancel := context.WithTimeout(ctx, 20*time.Second)
		defer cancel()
		args := []string{"--dump-single-json", "--no-playlist", "--no-warnings"}
		args = append(args, runtimeFlags...)
		args = append(args, extraArgs...)
		if cookiesActive {
			args = append(args, "--cookies", cookiesPath)
		}
		args = append(args, key)
		cmd := exec.CommandContext(inspectCtx, ytdlpPath, args...)
		return cmd.Output()
	}

	out, err := runInspect()
	if err != nil && cookiesActive && ctx.Err() == nil {
		out, err = runInspect("--extractor-args", "youtube:player_client=web_safari,web,mweb")
	}
	if err != nil {
		return youtubeMediaTrackCatalog{}, err
	}

	audioOpts, subEntries, parseErr := parseYouTubeMediaTracks(out)
	if parseErr != nil {
		return youtubeMediaTrackCatalog{}, parseErr
	}

	cat := youtubeMediaTrackCatalog{
		AudioTracks: audioOpts,
		Subtitles:   subEntries,
		ExpiresAt:   time.Now().Add(20 * time.Minute),
	}
	e.mediaCatalogMu.Lock()
	e.mediaCatalogCache[key] = cat
	e.mediaCatalogMu.Unlock()
	return cat, nil
}

func (e *PlayerEngine) inspectTrackMediaAsync(ctx context.Context, gen uint64, trackURL string) {
	e.mu.Lock()
	allowAudio := e.cfg.EnableAudioTracks
	allowSubs := e.cfg.EnableSubtitles
	e.mu.Unlock()
	if (!allowAudio && !allowSubs) || !isYouTubeTarget(trackURL) {
		return
	}

	cat, err := e.fetchYouTubeMediaCatalog(ctx, trackURL)
	if err != nil || ctx.Err() != nil {
		if err != nil && ctx.Err() == nil {
			log.Printf("[youtube-music] [tracks] Falha ao listar faixas de audio/legendas: %v", err)
		}
		return
	}

	subOpts := make([]MediaTrackOption, 0, len(cat.Subtitles))
	for _, s := range cat.Subtitles {
		subOpts = append(subOpts, s.Option)
	}

	updated := false
	e.mu.Lock()
	if e.playbackGen == gen && e.current != nil && e.current.URL == trackURL {
		if e.cfg.EnableAudioTracks {
			e.audioTracks = cat.AudioTracks
		} else {
			e.audioTracks = nil
		}
		if e.cfg.EnableSubtitles {
			e.subtitleTracks = subOpts
		} else {
			e.subtitleTracks = nil
		}
		updated = true
	}
	e.mu.Unlock()
	if updated {
		_ = e.syncPlayerMessage()
	}
}

func (e *PlayerEngine) applyAudioTrackSelection(rawVal, reqBy string) map[string]interface{} {
	cleanLang := sanitizeAudioLang(rawVal)
	e.mu.Lock()
	if !e.cfg.EnableAudioTracks {
		e.mu.Unlock()
		return map[string]interface{}{"ok": false, "error": "Selecao de faixa de audio esta desativada nas configuracoes do plugin."}
	}
	if strings.TrimSpace(rawVal) != "" && cleanLang == "" && !strings.EqualFold(rawVal, "default") && !strings.EqualFold(rawVal, "padrao") && !strings.EqualFold(rawVal, "padrão") {
		e.mu.Unlock()
		return map[string]interface{}{"ok": false, "error": "Idioma de audio invalido."}
	}
	// Resolve short prefix (e.g. "pt", "en", "original") against detected audio tracks
	if cleanLang != "" && len(e.audioTracks) > 0 {
		matched := false
		for _, a := range e.audioTracks {
			if strings.EqualFold(a.ID, cleanLang) || strings.EqualFold(a.Lang, cleanLang) {
				cleanLang = a.Lang
				matched = true
				break
			}
		}
		if !matched {
			lowerWant := strings.ToLower(cleanLang)
			for _, a := range e.audioTracks {
				if lowerWant == "original" && strings.Contains(strings.ToLower(a.Label), "(original)") {
					cleanLang = a.Lang
					break
				}
				if strings.HasPrefix(strings.ToLower(a.Lang), lowerWant) {
					cleanLang = a.Lang
					break
				}
			}
		}
	}

	e.selectedAudioLang = cleanLang
	label := "padrao"
	if cleanLang != "" {
		label = formatLanguageLabel(cleanLang)
		for _, a := range e.audioTracks {
			if strings.EqualFold(a.Lang, cleanLang) {
				label = a.Label
				break
			}
		}
	}
	e.statusNote = fmt.Sprintf("Faixa de audio alterada para %s (%s)", label, reqBy)
	log.Printf("[youtube-music] [tracks] Faixa de audio=%q por %s", cleanLang, reqBy)
	if e.current != nil && e.voiceChannelID != "" {
		resumeSec := e.snapshotCurrentElapsedLocked()
		if !e.isPaused {
			e.startCurrentTrackLocked(resumeSec)
		} else {
			e.elapsedSec = resumeSec
		}
	}
	e.mu.Unlock()
	_ = e.syncPlayerMessage()
	return map[string]interface{}{"ok": true, "selected_audio_lang": cleanLang}
}

func (e *PlayerEngine) applySubtitleSelection(rawVal, reqBy string) map[string]interface{} {
	trimmed := strings.TrimSpace(rawVal)
	lower := strings.ToLower(trimmed)
	e.mu.Lock()
	if !e.cfg.EnableSubtitles {
		e.mu.Unlock()
		return map[string]interface{}{"ok": false, "error": "Legendas estao desativadas nas configuracoes do plugin."}
	}

	subID := trimmed
	if trimmed == "" || lower == "off" || lower == "none" || lower == "desligar" || lower == "desativar" {
		subID = ""
	} else if len(e.subtitleTracks) > 0 && !strings.HasPrefix(trimmed, "manual:") && !strings.HasPrefix(trimmed, "auto:") {
		// Match manual subtitle first, then auto caption by exact lang or prefix
		found := ""
		for _, s := range e.subtitleTracks {
			if !s.Auto && strings.EqualFold(s.Lang, trimmed) {
				found = s.ID
				break
			}
		}
		if found == "" {
			for _, s := range e.subtitleTracks {
				if !s.Auto && strings.HasPrefix(strings.ToLower(s.Lang), lower) {
					found = s.ID
					break
				}
			}
		}
		if found == "" {
			for _, s := range e.subtitleTracks {
				if s.Auto && strings.EqualFold(s.Lang, trimmed) {
					found = s.ID
					break
				}
			}
		}
		if found == "" {
			for _, s := range e.subtitleTracks {
				if s.Auto && strings.HasPrefix(strings.ToLower(s.Lang), lower) {
					found = s.ID
					break
				}
			}
		}
		if found != "" {
			subID = found
		}
	}

	e.selectedSubtitleID = subID
	videoActive := e.cfg.EnableVideoStreaming && e.videoEnabled
	if subID == "" {
		e.statusNote = "Legenda desativada por " + reqBy
	} else {
		label := subID
		for _, s := range e.subtitleTracks {
			if s.ID == subID {
				label = s.Label
				break
			}
		}
		if !videoActive {
			e.statusNote = fmt.Sprintf("Legenda alterada para %s (%s). Ative o modo video para exibir legendas na tela.", label, reqBy)
		} else {
			e.statusNote = fmt.Sprintf("Legenda alterada para %s (%s)", label, reqBy)
		}
	}
	log.Printf("[youtube-music] [tracks] Legenda=%q (video=%v) por %s", subID, videoActive, reqBy)
	if e.current != nil && e.voiceChannelID != "" && videoActive {
		resumeSec := e.snapshotCurrentElapsedLocked()
		if !e.isPaused {
			e.startCurrentTrackLocked(resumeSec)
		} else {
			e.elapsedSec = resumeSec
		}
	}
	e.mu.Unlock()
	_ = e.syncPlayerMessage()
	return map[string]interface{}{"ok": true, "selected_subtitle_id": subID}
}

func (e *PlayerEngine) runPlaybackWorker(
	ctx context.Context,
	gen uint64,
	track QueueTrack,
	voiceID, voiceName string,
	volumePercent, startSec int,
	wantVideo bool,
	videoQuality string,
) {
	log.Printf("[youtube-music] [player] Tocando %q (%s) inicio=%s vol=%d%% video=%v sala=%q", track.Title, track.DurationLabel, formatDuration(startSec), volumePercent, wantVideo, voiceName)
	if err := e.voicePlayer.EnsureConnected(voiceID, voiceName); err != nil {
		if ctx.Err() != nil {
			return
		}
		log.Printf("[youtube-music] Erro ao entrar na sala de voz %s: %v", voiceID, err)
		e.mu.Lock()
		if e.playbackGen == gen {
			e.statusNote = fmt.Sprintf("Erro ao entrar na sala de voz: %v", err)
			e.isPlaying = false
			e.current = nil
			e.voiceChannelID = ""
			e.voiceChannelName = ""
			e.stopPlaybackLocked()
		}
		e.mu.Unlock()
		e.voicePlayer.Disconnect()
		_ = e.syncPlayerMessage()
		return
	}

	isPausedFn := func() bool {
		e.mu.Lock()
		paused := e.isPaused
		e.mu.Unlock()
		return paused
	}
	onProgressSec := func(sec int) {
		shouldSync := false
		e.mu.Lock()
		if e.playbackGen == gen {
			e.elapsedSec = sec
			e.positionUpdatedAt = time.Now().UnixMilli()
			if !e.audioFlowing {
				e.audioFlowing = true
				shouldSync = true
			}
		}
		e.mu.Unlock()
		if shouldSync {
			go func() {
				_ = e.syncPlayerMessage()
			}()
		}
	}

	var finishedNormally bool
	var err error
	playedWithVideo := false

	if track.DirectAudio {
		wantVideo = false
	}

	if track.URL == "" && track.SearchQuery != "" {
		resolved, matchErr := e.resolveLazyTrackMatch(ctx, track)
		if ctx.Err() != nil {
			return
		}
		if matchErr != nil {
			err = matchErr
		} else {
			track = resolved
			thumbUpdated := false
			e.mu.Lock()
			if e.playbackGen == gen && e.current != nil {
				e.current.URL = track.URL
				if e.current.DurationSec <= 0 && track.DurationSec > 0 {
					e.current.DurationSec = track.DurationSec
					e.current.DurationLabel = track.DurationLabel
				}
				if (e.current.Thumbnail == "" || e.current.CoverFallback) && track.Thumbnail != "" && e.current.Thumbnail != track.Thumbnail {
					e.current.Thumbnail = track.Thumbnail
					e.current.CoverFallback = track.CoverFallback
					thumbUpdated = true
				}
			}
			e.mu.Unlock()
			if thumbUpdated {
				go func() {
					_ = e.syncPlayerMessage()
				}()
			}
		}
	}

	if err == nil && track.URL != "" {
		if track.DirectAudio {
			e.voicePlayer.MarkDirectAudioURL(track.URL)
		}
		go e.prefetchNextTrack(gen)

		e.mu.Lock()
		allowAudio := e.cfg.EnableAudioTracks
		allowSubs := e.cfg.EnableSubtitles
		selectedAudio := ""
		selectedSubID := ""
		if allowAudio {
			selectedAudio = e.selectedAudioLang
		}
		if allowSubs {
			selectedSubID = e.selectedSubtitleID
		}
		e.mu.Unlock()

		isYTTrack := isYouTubeTarget(track.URL)
		if isYTTrack && (allowAudio || allowSubs) {
			go e.inspectTrackMediaAsync(ctx, gen, track.URL)
		}

		localSubPath := ""
		fontsDir := ""
		subCleanup := func() {}
		if wantVideo && allowSubs && selectedSubID != "" && isYTTrack {
			ffmpegBin := findFFmpegBinary()
			if !ffmpegSupportsSubtitlesFilter(ffmpegBin) {
				log.Printf("[youtube-music] [tracks] FFmpeg sem suporte ao filtro subtitles (libass) - seguindo sem legenda")
				e.mu.Lock()
				if e.playbackGen == gen {
					e.statusNote = "Legenda indisponivel para este video - seguindo sem legenda."
				}
				e.mu.Unlock()
			} else if cat, catErr := e.fetchYouTubeMediaCatalog(ctx, track.URL); catErr == nil {
				subURL := ""
				for _, s := range cat.Subtitles {
					if s.Option.ID == selectedSubID {
						subURL = s.URL
						break
					}
				}
				if subURL != "" {
					if tmpPath, cueCount, cleanupFn, dlErr := downloadSubtitleToTempSRT(ctx, subURL, startSec); dlErr == nil {
						localSubPath = tmpPath
						subCleanup = cleanupFn
						if fDir, fErr := ensureEmbeddedSubtitleFontsDir(e.dataDir); fErr == nil {
							fontsDir = fDir
						} else {
							log.Printf("[youtube-music] [tracks] Aviso ao extrair fontes embutidas: %v", fErr)
						}
						log.Printf("[youtube-music] [tracks] Legenda preparada (%d blocos, inicio=%ds, fontsdir=%q)", cueCount, startSec, fontsDir)
					} else if ctx.Err() == nil {
						log.Printf("[youtube-music] [tracks] Falha ao baixar legenda (%v) - seguindo sem legenda", dlErr)
						e.mu.Lock()
						if e.playbackGen == gen {
							e.statusNote = "Legenda indisponivel para este video - seguindo sem legenda."
						}
						e.mu.Unlock()
					}
				} else {
					log.Printf("[youtube-music] [tracks] Legenda %q nao encontrada no catalogo do video", selectedSubID)
					e.mu.Lock()
					if e.playbackGen == gen {
						e.statusNote = "Legenda indisponivel para este video - seguindo sem legenda."
					}
					e.mu.Unlock()
				}
			} else if ctx.Err() == nil {
				log.Printf("[youtube-music] [tracks] Falha ao buscar catalogo de legendas (%v)", catErr)
				e.mu.Lock()
				if e.playbackGen == gen {
					e.statusNote = "Legenda indisponivel para este video - seguindo sem legenda."
				}
				e.mu.Unlock()
			}
		}
		defer subCleanup()

		if wantVideo {
			if enableErr := e.voicePlayer.EnableVideoTrack(); enableErr != nil {
				log.Printf("[youtube-music] [stream] Nao foi possivel ativar video na tela (%v) - seguindo somente audio", enableErr)
				e.voicePlayer.DisableVideoTrack()
				e.mu.Lock()
				if e.playbackGen == gen {
					e.statusNote = "Video indisponivel para esta faixa - tocando somente audio."
				}
				e.mu.Unlock()
			} else {
				wroteAny, videoFinished, videoErr := e.voicePlayer.PlayVideoStreamWithOptions(
					ctx,
					track.URL,
					videoQuality,
					selectedAudio,
					localSubPath,
					fontsDir,
					volumePercent,
					startSec,
					onProgressSec,
				)
				if ctx.Err() != nil {
					return
				}
				if videoErr != nil && !wroteAny {
					log.Printf("[youtube-music] [stream] Falha ao iniciar video (%v) - fallback automatico para somente audio", videoErr)
					e.voicePlayer.DisableVideoTrack()
					e.mu.Lock()
					if e.playbackGen == gen {
						e.statusNote = "Video indisponivel para esta faixa - tocando somente audio."
					}
					e.mu.Unlock()
				} else {
					playedWithVideo = true
					finishedNormally = videoFinished
					err = videoErr
				}
			}
		} else {
			e.voicePlayer.DisableVideoTrack()
		}

		if !playedWithVideo {
			if ctx.Err() != nil {
				return
			}
			finishedNormally, err = e.voicePlayer.PlayStreamWithAudio(
				ctx,
				track.URL,
				selectedAudio,
				volumePercent,
				startSec,
				isPausedFn,
				onProgressSec,
			)
		}
	}

	if ctx.Err() != nil {
		return
	}

	disableScreenAfter := false
	e.mu.Lock()
	if e.playbackGen != gen {
		e.mu.Unlock()
		return
	}

	if err != nil {
		log.Printf("[youtube-music] Erro ao tocar '%s': %v", track.Title, err)
		e.statusNote = fmt.Sprintf("Falha ao reproduzir '%s': %v", track.Title, err)
	}

	if finishedNormally || err != nil {
		if e.current != nil {
			if e.loopMode == "track" && err == nil {
				log.Printf("[youtube-music] [player] Repetindo faixa %q (loop=track)", e.current.Title)
				e.statusNote = "Repetindo faixa atual"
				e.startCurrentTrackLocked(0)
				e.mu.Unlock()
				_ = e.syncPlayerMessage()
				return
			}
			if e.loopMode == "queue" {
				e.queue = append(e.queue, *e.current)
			}
			e.history = append(e.history, *e.current)
		}

		if len(e.queue) > 0 {
			nextTr := e.queue[0]
			e.queue = e.queue[1:]
			e.current = &nextTr
			e.resetTrackMediaSelectionsLocked()
			e.statusNote = "Tocando agora: " + nextTr.Title
			log.Printf("[youtube-music] [player] Avancando para proxima da fila: %q (%d restante(s))", nextTr.Title, len(e.queue))
			e.startCurrentTrackLocked(0)
		} else {
			e.current = nil
			e.resetTrackMediaSelectionsLocked()
			e.isPlaying = false
			e.isPaused = false
			e.stopPlaybackLocked()
			disableScreenAfter = playedWithVideo
			if err == nil {
				e.statusNote = "Fila encerrada."
				log.Printf("[youtube-music] [player] Faixa %q finalizada - fila vazia", track.Title)
			}
			e.scheduleIdleDisconnectLocked()
		}
	}
	e.mu.Unlock()
	if disableScreenAfter {
		go e.voicePlayer.DisableVideoTrack()
	}
	_ = e.syncPlayerMessage()
}

func (e *PlayerEngine) handleRoomOccupancyChange(botPresent bool, humanCount int) {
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
		e.resetTrackMediaSelectionsLocked()
		e.queue = nil
		e.history = nil
		e.isPlaying = false
		e.isPaused = false
		e.queuePage = 1
		e.voiceChannelID = ""
		e.voiceChannelName = ""
		e.statusNote = "Bot desconectado da sala de voz."
		e.mu.Unlock()

		e.voicePlayer.Disconnect()
		_ = e.syncPlayerMessage()
		return
	}
	if humanCount > 0 {
		if e.emptyRoomTimer != nil {
			log.Printf("[youtube-music] [voice] Usuario presente na sala (%d humano(s)) - timer cancelado", humanCount)
		}
		e.cancelEmptyRoomTimerLocked()
		e.mu.Unlock()
		return
	}
	e.scheduleEmptyRoomDisconnectLocked()
	e.mu.Unlock()
}

func (e *PlayerEngine) enqueueTracks(tracks []QueueTrack, voiceChannelID, voiceChannelName string) (int, bool) {
	e.mu.Lock()
	e.cancelIdleTimerLocked()
	e.cancelEmptyRoomTimerLocked()
	e.voiceChannelID = voiceChannelID
	if voiceChannelName != "" {
		e.voiceChannelName = voiceChannelName
	}
	startedNew := false
	for _, tr := range tracks {
		if e.current == nil {
			copyTr := tr
			e.current = &copyTr
			startedNew = true
		} else {
			e.queue = append(e.queue, tr)
		}
	}
	count := len(tracks)
	if startedNew && e.current != nil {
		e.resetTrackMediaSelectionsLocked()
		if count > 1 {
			e.statusNote = fmt.Sprintf("Playlist carregada (%d faixas). Tocando: %s", count, e.current.Title)
		} else {
			e.statusNote = "Conectando e tocando: " + e.current.Title
		}
		e.startCurrentTrackLocked(0)
	} else {
		e.statusNote = fmt.Sprintf("%d faixa(s) adicionada(s) na fila.", count)
	}
	e.mu.Unlock()

	var spotifyNeedThumb []string
	for _, tr := range tracks {
		if tr.Source == sourceSpotify && tr.SourceTrackID != "" && tr.CoverFallback {
			spotifyNeedThumb = append(spotifyNeedThumb, tr.SourceTrackID)
		}
	}
	if len(spotifyNeedThumb) > 0 {
		go e.enrichSpotifyPlaylistThumbnails(spotifyNeedThumb)
	}
	return count, startedNew
}

func (e *PlayerEngine) handleChatEvent(ev ChatEventPayload) {
	e.mu.Lock()
	targetChan := e.cfg.TextChannelID
	autoDelete := e.cfg.AutoDeleteRequests
	maxPlaylist := e.cfg.MaxPlaylistItems
	curVoiceID := e.voiceChannelID
	e.mu.Unlock()

	if targetChan == "" || ev.ChannelID != targetChan {
		return
	}
	if ev.UserID == e.botUserID {
		return
	}

	prompt := strings.TrimSpace(ev.Content)
	if autoDelete {
		go e.deleteMessage(ev.MessageID)
	}
	if prompt == "" {
		return
	}

	// Mandatory check: requester MUST be connected to a voice channel on this server
	if strings.TrimSpace(ev.VoiceChannelID) == "" {
		log.Printf("[youtube-music] [chat] Pedido ignorado de %s (%s): usuario fora de canal de voz", ev.Username, prompt)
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

	reqBy := ev.DisplayName
	if reqBy == "" {
		reqBy = ev.Username
	}
	lowerPrompt := strings.ToLower(prompt)
	if lowerPrompt == "!audio" || strings.HasPrefix(lowerPrompt, "!audio ") {
		arg := strings.TrimSpace(prompt[len("!audio"):])
		resp := e.applyAudioTrackSelection(arg, reqBy)
		if errMsg, ok := resp["error"].(string); ok && errMsg != "" {
			e.mu.Lock()
			e.statusNote = errMsg
			e.mu.Unlock()
			_ = e.syncPlayerMessage()
		}
		return
	}
	for _, cmd := range []string{"!sub", "!legenda"} {
		if lowerPrompt == cmd || strings.HasPrefix(lowerPrompt, cmd+" ") {
			arg := strings.TrimSpace(prompt[len(cmd):])
			resp := e.applySubtitleSelection(arg, reqBy)
			if errMsg, ok := resp["error"].(string); ok && errMsg != "" {
				e.mu.Lock()
				e.statusNote = errMsg
				e.mu.Unlock()
				_ = e.syncPlayerMessage()
			}
			return
		}
	}
	log.Printf("[youtube-music] [chat] Pedido de %s (voz=%q): %q", reqBy, ev.VoiceChannelName, prompt)
	tracks, err := e.resolveTracks(prompt, reqBy, maxPlaylist)
	if err != nil {
		log.Printf("[youtube-music] [chat] Erro ao resolver pedido %q: %v", prompt, err)
		e.mu.Lock()
		e.statusNote = fmt.Sprintf("Nao foi possivel carregar '%s': %v", prompt, err)
		e.mu.Unlock()
		_ = e.syncPlayerMessage()
		return
	}

	added, _ := e.enqueueTracks(tracks, ev.VoiceChannelID, ev.VoiceChannelName)
	log.Printf("[youtube-music] [chat] %d faixa(s) adicionada(s) por %s", added, reqBy)
	if err := e.syncPlayerMessage(); err != nil {
		log.Printf("[youtube-music] Erro ao atualizar player no canal: %v", err)
	}
}

func moveQueueItem(queue []QueueTrack, from, to int) ([]QueueTrack, bool) {
	if from < 0 || from >= len(queue) || to < 0 || to >= len(queue) || from == to {
		return queue, false
	}
	next := make([]QueueTrack, len(queue))
	copy(next, queue)
	item := next[from]
	if from < to {
		copy(next[from:to], next[from+1:to+1])
	} else {
		copy(next[to+1:from+1], next[to:from])
	}
	next[to] = item
	return next, true
}

func (e *PlayerEngine) buildFullQueueSnapshotLocked() []BotCardQueueItem {
	items := make([]BotCardQueueItem, 0, len(e.queue))
	for i, tr := range e.queue {
		items = append(items, BotCardQueueItem{
			Index:         i,
			Title:         tr.Title,
			Artist:        tr.Artist,
			DurationLabel: tr.DurationLabel,
			Thumbnail:     tr.Thumbnail,
			URL:           tr.URL,
			RequestedBy:   tr.RequestedBy,
		})
	}
	return items
}

func (e *PlayerEngine) handleInteract(req InteractRequest) map[string]interface{} {
	e.mu.Lock()
	targetChan := e.cfg.TextChannelID
	maxPlaylist := e.cfg.MaxPlaylistItems
	curVoiceID := e.voiceChannelID
	e.mu.Unlock()

	if targetChan != "" && req.ChannelID != "" && req.ChannelID != targetChan {
		return map[string]interface{}{"ok": false, "error": "Interacao fora do canal configurado para o player."}
	}

	reqBy := req.DisplayName
	if reqBy == "" {
		reqBy = req.Username
	}

	// Search and full queue listing are read-only and do not require voice channel membership
	if req.Action == "search" {
		items, err := e.searchTracks(req.Value)
		if err != nil {
			return map[string]interface{}{"ok": false, "error": err.Error()}
		}
		return map[string]interface{}{"ok": true, "search_results": items}
	}
	if req.Action == "queue_list" {
		e.mu.Lock()
		items := e.buildFullQueueSnapshotLocked()
		var nowPlaying *QueueTrack
		if e.current != nil {
			cp := *e.current
			nowPlaying = &cp
		}
		e.mu.Unlock()
		return map[string]interface{}{
			"ok":          true,
			"queue":       items,
			"queue_total": len(items),
			"now_playing": nowPlaying,
		}
	}

	if strings.TrimSpace(req.VoiceChannelID) == "" {
		if req.Action != "stop" || !req.IsAdmin {
			return map[string]interface{}{"ok": false, "error": "Voce precisa estar em um canal de voz para usar o player."}
		}
	}
	if curVoiceID != "" && req.VoiceChannelID != curVoiceID && !req.IsAdmin {
		return map[string]interface{}{"ok": false, "error": "Entre no mesmo canal de voz do bot para controlar o player."}
	}
	if req.Action == "enqueue" && curVoiceID != "" && req.VoiceChannelID != curVoiceID {
		return map[string]interface{}{"ok": false, "error": "O bot ja esta tocando em outra sala de voz."}
	}

	switch req.Action {
	case "enqueue":
		tracks, err := e.resolveTracks(req.Value, reqBy, maxPlaylist)
		if err != nil {
			log.Printf("[youtube-music] [interact] Erro ao adicionar %q (%s): %v", req.Value, reqBy, err)
			return map[string]interface{}{"ok": false, "error": err.Error()}
		}
		added, _ := e.enqueueTracks(tracks, req.VoiceChannelID, req.VoiceChannelName)
		log.Printf("[youtube-music] [interact] %s adicionou %d faixa(s) na fila", reqBy, added)
		_ = e.syncPlayerMessage()
		return map[string]interface{}{"ok": true, "message": fmt.Sprintf("%d faixa(s) adicionada(s) na fila.", added)}

	case "play_pause":
		var pauseLoopEpoch int64
		startPauseLoop := false
		e.mu.Lock()
		if e.current != nil {
			videoMode := e.cfg.EnableVideoStreaming && e.videoEnabled
			if !e.isPaused {
				savedSec := e.snapshotCurrentElapsedLocked()
				e.stopPlaybackLocked()
				pauseLoopEpoch = e.voicePlayer.BeginPlaybackEpoch()
				e.isPaused = true
				e.isPlaying = false
				e.elapsedSec = savedSec
				e.statusNote = "Reproducao pausada por " + reqBy
				startPauseLoop = true
				if videoMode {
					log.Printf("[youtube-music] [player] Pausado (video) em %s por %s", formatDuration(savedSec), reqBy)
				} else {
					log.Printf("[youtube-music] [player] Pausado em %s por %s", formatDuration(savedSec), reqBy)
				}
			} else {
				resumeSec := max(0, e.elapsedSec)
				e.statusNote = "Reproducao retomada por " + reqBy
				e.startCurrentTrackLocked(resumeSec)
				if videoMode {
					log.Printf("[youtube-music] [player] Retomado (video) em %s por %s", formatDuration(resumeSec), reqBy)
				} else {
					log.Printf("[youtube-music] [player] Retomado em %s por %s", formatDuration(resumeSec), reqBy)
				}
			}
		} else if len(e.queue) > 0 {
			first := e.queue[0]
			e.queue = e.queue[1:]
			e.current = &first
			e.voiceChannelID = req.VoiceChannelID
			if req.VoiceChannelName != "" {
				e.voiceChannelName = req.VoiceChannelName
			}
			e.statusNote = "Tocando: " + first.Title
			e.startCurrentTrackLocked(0)
		}
		e.mu.Unlock()
		if startPauseLoop {
			e.voicePlayer.StartPauseLoopForEpoch(pauseLoopEpoch)
		}
		_ = e.syncPlayerMessage()
		return map[string]interface{}{"ok": true}

	case "toggle_video":
		e.mu.Lock()
		if !e.cfg.EnableVideoStreaming {
			e.mu.Unlock()
			return map[string]interface{}{"ok": false, "error": "Transmissao de video esta desativada nas configuracoes do plugin."}
		}
		e.videoEnabled = !e.videoEnabled
		nowEnabled := e.videoEnabled
		if nowEnabled {
			e.statusNote = "Modo video ativado por " + reqBy
		} else {
			e.statusNote = "Modo video desativado por " + reqBy
		}
		log.Printf("[youtube-music] [player] Modo video=%v por %s", nowEnabled, reqBy)

		disableScreenNow := false
		startPauseLoop := false
		var pauseLoopEpoch int64
		if e.current != nil && e.voiceChannelID != "" {
			resumeSec := e.snapshotCurrentElapsedLocked()
			if !e.isPaused {
				e.startCurrentTrackLocked(resumeSec)
			} else {
				e.elapsedSec = resumeSec
				if !nowEnabled {
					disableScreenNow = true
					pauseLoopEpoch = e.voicePlayer.BeginPlaybackEpoch()
					startPauseLoop = true
				}
			}
		} else if !nowEnabled {
			disableScreenNow = true
		} else if e.isPaused {
			pauseLoopEpoch = e.voicePlayer.BeginPlaybackEpoch()
			startPauseLoop = true
		}
		e.mu.Unlock()
		if disableScreenNow {
			e.voicePlayer.DisableVideoTrack()
		}
		if startPauseLoop {
			e.voicePlayer.StartPauseLoopForEpoch(pauseLoopEpoch)
		}
		_ = e.syncPlayerMessage()
		return map[string]interface{}{"ok": true, "video_enabled": nowEnabled}

	case "set_audio":
		return e.applyAudioTrackSelection(req.Value, reqBy)

	case "set_subtitle":
		return e.applySubtitleSelection(req.Value, reqBy)

	case "seek":
		targetSec, parseErr := strconv.Atoi(strings.TrimSpace(req.Value))
		if parseErr != nil {
			return map[string]interface{}{"ok": false, "error": "Posicao de tempo invalida."}
		}
		e.mu.Lock()
		if e.current == nil {
			e.mu.Unlock()
			return map[string]interface{}{"ok": false, "error": "Nenhuma musica tocando no momento."}
		}
		if e.current.DurationSec <= 0 {
			e.mu.Unlock()
			return map[string]interface{}{"ok": false, "error": "Nao e possivel avancar/retroceder em transmissao ao vivo."}
		}
		if targetSec < 0 {
			targetSec = 0
		}
		maxTarget := max(0, e.current.DurationSec-1)
		if targetSec > maxTarget {
			targetSec = maxTarget
		}
		e.statusNote = fmt.Sprintf("Posicao ajustada para %s (%s)", formatDuration(targetSec), reqBy)
		log.Printf("[youtube-music] [player] Seek para %s por %s", formatDuration(targetSec), reqBy)
		e.startCurrentTrackLocked(targetSec)
		e.mu.Unlock()
		_ = e.syncPlayerMessage()
		return map[string]interface{}{"ok": true}

	case "next":
		disableScreenAfter := false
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
				e.current = &nextTr
				e.resetTrackMediaSelectionsLocked()
				e.statusNote = "Pulou para: " + nextTr.Title + " (" + reqBy + ")"
				e.startCurrentTrackLocked(0)
			} else {
				e.current = nil
				e.resetTrackMediaSelectionsLocked()
				e.isPlaying = false
				e.isPaused = false
				e.statusNote = "Fila encerrada (" + reqBy + ")."
				e.scheduleIdleDisconnectLocked()
				disableScreenAfter = true
			}
		}
		e.mu.Unlock()
		if disableScreenAfter {
			go e.voicePlayer.DisableVideoTrack()
		}
		_ = e.syncPlayerMessage()
		return map[string]interface{}{"ok": true}

	case "prev":
		e.mu.Lock()
		if len(e.history) > 0 {
			e.stopPlaybackLocked()
			prevTr := e.history[len(e.history)-1]
			e.history = e.history[:len(e.history)-1]
			if e.current != nil {
				e.queue = append([]QueueTrack{*e.current}, e.queue...)
			}
			e.current = &prevTr
			e.resetTrackMediaSelectionsLocked()
			e.statusNote = "Voltou para: " + prevTr.Title + " (" + reqBy + ")"
			e.startCurrentTrackLocked(0)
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
		e.resetTrackMediaSelectionsLocked()
		e.queue = nil
		e.history = nil
		e.isPlaying = false
		e.isPaused = false
		e.queuePage = 1
		e.voiceChannelID = ""
		e.voiceChannelName = ""
		e.statusNote = "Player parado por " + reqBy
		e.mu.Unlock()
		log.Printf("[youtube-music] [player] Player parado por %s", reqBy)
		e.voicePlayer.Disconnect()
		_ = e.syncPlayerMessage()
		return map[string]interface{}{"ok": true}

	case "shuffle":
		e.mu.Lock()
		e.shuffle = false
		if len(e.queue) > 1 {
			r := rand.New(rand.NewSource(time.Now().UnixNano()))
			r.Shuffle(len(e.queue), func(i, j int) {
				e.queue[i], e.queue[j] = e.queue[j], e.queue[i]
			})
			e.statusNote = "Fila embaralhada por " + reqBy
		} else {
			e.statusNote = "Adicione pelo menos 2 faixas na fila para embaralhar."
		}
		items := e.buildFullQueueSnapshotLocked()
		e.mu.Unlock()
		_ = e.syncPlayerMessage()
		return map[string]interface{}{"ok": true, "queue": items, "queue_total": len(items)}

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
		e.statusNote = "Modo repetir: " + e.loopMode
		e.mu.Unlock()
		_ = e.syncPlayerMessage()
		return map[string]interface{}{"ok": true}

	case "vol_down":
		e.mu.Lock()
		e.volume = max(10, e.volume-10)
		newVol := e.volume
		e.statusNote = fmt.Sprintf("Volume ajustado para %d%%", newVol)
		e.mu.Unlock()
		log.Printf("[youtube-music] [player] Volume alterado para %d%% por %s", newVol, reqBy)
		e.voicePlayer.SetVolume(newVol)
		_ = e.syncPlayerMessage()
		return map[string]interface{}{"ok": true}

	case "vol_up":
		e.mu.Lock()
		e.volume = min(150, e.volume+10)
		newVol := e.volume
		e.statusNote = fmt.Sprintf("Volume ajustado para %d%%", newVol)
		e.mu.Unlock()
		log.Printf("[youtube-music] [player] Volume alterado para %d%% por %s", newVol, reqBy)
		e.voicePlayer.SetVolume(newVol)
		_ = e.syncPlayerMessage()
		return map[string]interface{}{"ok": true}

	case "queue_play":
		idx, err := strconv.Atoi(strings.TrimSpace(req.Value))
		if err != nil {
			return map[string]interface{}{"ok": false, "error": "indice invalido"}
		}
		e.mu.Lock()
		if idx >= 0 && idx < len(e.queue) {
			e.stopPlaybackLocked()
			if e.current != nil {
				e.history = append(e.history, *e.current)
			}
			chosen := e.queue[idx]
			e.queue = append(e.queue[:idx], e.queue[idx+1:]...)
			e.current = &chosen
			e.resetTrackMediaSelectionsLocked()
			if e.voiceChannelID == "" {
				e.voiceChannelID = req.VoiceChannelID
				e.voiceChannelName = req.VoiceChannelName
			}
			e.statusNote = "Tocando: " + chosen.Title + " (" + reqBy + ")"
			e.startCurrentTrackLocked(0)
		}
		items := e.buildFullQueueSnapshotLocked()
		e.mu.Unlock()
		_ = e.syncPlayerMessage()
		return map[string]interface{}{"ok": true, "queue": items, "queue_total": len(items)}

	case "queue_remove":
		idx, err := strconv.Atoi(strings.TrimSpace(req.Value))
		if err != nil {
			return map[string]interface{}{"ok": false, "error": "indice invalido"}
		}
		e.mu.Lock()
		if idx >= 0 && idx < len(e.queue) {
			e.queue = append(e.queue[:idx], e.queue[idx+1:]...)
			e.statusNote = "Faixa removida da fila."
		}
		items := e.buildFullQueueSnapshotLocked()
		e.mu.Unlock()
		_ = e.syncPlayerMessage()
		return map[string]interface{}{"ok": true, "queue": items, "queue_total": len(items)}

	case "queue_move_top":
		idx, err := strconv.Atoi(strings.TrimSpace(req.Value))
		if err != nil {
			return map[string]interface{}{"ok": false, "error": "indice invalido"}
		}
		e.mu.Lock()
		if idx > 0 && idx < len(e.queue) {
			if moved, ok := moveQueueItem(e.queue, idx, 0); ok {
				e.queue = moved
				e.statusNote = fmt.Sprintf("Movida para proxima: %s (%s)", e.queue[0].Title, reqBy)
			}
		}
		items := e.buildFullQueueSnapshotLocked()
		e.mu.Unlock()
		_ = e.syncPlayerMessage()
		return map[string]interface{}{"ok": true, "queue": items, "queue_total": len(items)}

	case "queue_move_to":
		parts := strings.Split(strings.TrimSpace(req.Value), ":")
		if len(parts) != 2 {
			return map[string]interface{}{"ok": false, "error": "indice invalido"}
		}
		from, errFrom := strconv.Atoi(strings.TrimSpace(parts[0]))
		to, errTo := strconv.Atoi(strings.TrimSpace(parts[1]))
		if errFrom != nil || errTo != nil {
			return map[string]interface{}{"ok": false, "error": "indice invalido"}
		}
		e.mu.Lock()
		if from >= 0 && from < len(e.queue) {
			if to < 0 {
				to = 0
			}
			if to >= len(e.queue) {
				to = len(e.queue) - 1
			}
			if moved, ok := moveQueueItem(e.queue, from, to); ok {
				e.queue = moved
				e.statusNote = fmt.Sprintf("Faixa movida para #%d: %s (%s)", to+1, e.queue[to].Title, reqBy)
			}
		}
		items := e.buildFullQueueSnapshotLocked()
		e.mu.Unlock()
		_ = e.syncPlayerMessage()
		return map[string]interface{}{"ok": true, "queue": items, "queue_total": len(items)}

	case "queue_move_up":
		idx, err := strconv.Atoi(strings.TrimSpace(req.Value))
		if err != nil {
			return map[string]interface{}{"ok": false, "error": "indice invalido"}
		}
		e.mu.Lock()
		if idx > 0 && idx < len(e.queue) {
			e.queue[idx-1], e.queue[idx] = e.queue[idx], e.queue[idx-1]
		}
		items := e.buildFullQueueSnapshotLocked()
		e.mu.Unlock()
		_ = e.syncPlayerMessage()
		return map[string]interface{}{"ok": true, "queue": items, "queue_total": len(items)}

	case "queue_move_down":
		idx, err := strconv.Atoi(strings.TrimSpace(req.Value))
		if err != nil {
			return map[string]interface{}{"ok": false, "error": "indice invalido"}
		}
		e.mu.Lock()
		if idx >= 0 && idx+1 < len(e.queue) {
			e.queue[idx+1], e.queue[idx] = e.queue[idx], e.queue[idx+1]
		}
		items := e.buildFullQueueSnapshotLocked()
		e.mu.Unlock()
		_ = e.syncPlayerMessage()
		return map[string]interface{}{"ok": true, "queue": items, "queue_total": len(items)}

	case "queue_clear":
		e.mu.Lock()
		e.queue = nil
		e.queuePage = 1
		e.statusNote = "Fila limpa por " + reqBy
		items := e.buildFullQueueSnapshotLocked()
		e.mu.Unlock()
		_ = e.syncPlayerMessage()
		return map[string]interface{}{"ok": true, "queue": items, "queue_total": len(items)}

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
		port = "19091"
	}

	engine := newPlayerEngine()
	if engine.cfg.TextChannelID != "" {
		go func() {
			time.Sleep(1200 * time.Millisecond)
			if err := engine.syncPlayerMessage(); err != nil {
				log.Printf("[youtube-music] Nao foi possivel sincronizar player inicial: %v", err)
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

	addr := "127.0.0.1:" + port
	log.Printf("[youtube-music] Plugin v%s pronto em http://%s (canal configurado: %q)", pluginVersion, addr, engine.cfg.TextChannelID)
	if err := http.ListenAndServe(addr, mux); err != nil {
		log.Fatalf("[youtube-music] Erro fatal HTTP: %v", err)
	}
}
