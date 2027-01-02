package main

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"log"
	"math/big"
	"net"
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"sync"
	"time"
)

type QualityProfile struct {
	MaxHeight    int
	VideoBitrate int
	Label        string
}

type WatchQualityOption struct {
	Value   string `json:"value"`
	LabelEn string `json:"label_en"`
	LabelPt string `json:"label_pt"`
}

var qualityProfiles = map[string]QualityProfile{
	"480p":       {MaxHeight: 480, VideoBitrate: 1500000, Label: "480p"},
	"720p":       {MaxHeight: 720, VideoBitrate: 3000000, Label: "720p"},
	"720p_high":  {MaxHeight: 720, VideoBitrate: 5000000, Label: "720p High"},
	"1080p":      {MaxHeight: 1080, VideoBitrate: 5000000, Label: "1080p"},
	"1080p_high": {MaxHeight: 1080, VideoBitrate: 8000000, Label: "1080p High"},
	"1440p":      {MaxHeight: 1440, VideoBitrate: 10000000, Label: "1440p (2K)"},
	"1440p_high": {MaxHeight: 1440, VideoBitrate: 14000000, Label: "1440p (2K High)"},
	"2160p":      {MaxHeight: 2160, VideoBitrate: 16000000, Label: "2160p (4K)"},
	"2160p_high": {MaxHeight: 2160, VideoBitrate: 24000000, Label: "2160p (4K High)"},
}

var orderedQualityOptions = []WatchQualityOption{
	{Value: "480p", LabelEn: "480p (1.5 Mbps)", LabelPt: "480p (1,5 Mbps)"},
	{Value: "720p", LabelEn: "720p (3 Mbps)", LabelPt: "720p (3 Mbps)"},
	{Value: "720p_high", LabelEn: "720p High (5 Mbps)", LabelPt: "720p Alta (5 Mbps)"},
	{Value: "1080p", LabelEn: "1080p (5 Mbps)", LabelPt: "1080p (5 Mbps)"},
	{Value: "1080p_high", LabelEn: "1080p High (8 Mbps)", LabelPt: "1080p Alta (8 Mbps)"},
	{Value: "1440p", LabelEn: "1440p 2K (10 Mbps)", LabelPt: "1440p 2K (10 Mbps)"},
	{Value: "1440p_high", LabelEn: "1440p 2K High (14 Mbps)", LabelPt: "1440p 2K Alta (14 Mbps)"},
	{Value: "2160p", LabelEn: "2160p 4K (16 Mbps)", LabelPt: "2160p 4K (16 Mbps)"},
	{Value: "2160p_high", LabelEn: "2160p 4K High (24 Mbps)", LabelPt: "2160p 4K Alta (24 Mbps)"},
}

func resolveQualityProfile(q string) (string, QualityProfile) {
	trimmed := strings.ToLower(strings.TrimSpace(q))
	if prof, ok := qualityProfiles[trimmed]; ok {
		return trimmed, prof
	}
	return "720p", qualityProfiles["720p"]
}

// effectiveSourceTierHeight maps raw video dimensions (including 2.39:1 widescreen crops)
// to the highest standard output tier so plugins never hide 4K on letterboxed 3840x1600 files.
func effectiveSourceTierHeight(width, height int) int {
	if width <= 0 && height <= 0 {
		return 0
	}
	if height >= 2000 || width >= 3600 {
		return 2160
	}
	if height >= 1350 || width >= 2400 {
		return 1440
	}
	if height >= 960 || width >= 1750 {
		return 1080
	}
	if height >= 640 || width >= 1150 {
		return 720
	}
	return 480
}

func availableQualityOptionsForHeight(sourceTierHeight int) []WatchQualityOption {
	if sourceTierHeight <= 0 {
		out := make([]WatchQualityOption, len(orderedQualityOptions))
		copy(out, orderedQualityOptions)
		return out
	}
	out := make([]WatchQualityOption, 0, len(orderedQualityOptions))
	for _, opt := range orderedQualityOptions {
		if prof, ok := qualityProfiles[opt.Value]; ok && prof.MaxHeight <= sourceTierHeight {
			out = append(out, opt)
		}
	}
	if len(out) == 0 {
		return []WatchQualityOption{orderedQualityOptions[0]}
	}
	return out
}

func clampQualityForSource(requested string, sourceTierHeight int) string {
	qKey, prof := resolveQualityProfile(requested)
	if sourceTierHeight <= 0 || prof.MaxHeight <= sourceTierHeight {
		return qKey
	}
	isHigh := strings.HasSuffix(qKey, "_high")
	if sourceTierHeight >= 1440 {
		if isHigh {
			return "1440p_high"
		}
		return "1440p"
	}
	if sourceTierHeight >= 1080 {
		if isHigh {
			return "1080p_high"
		}
		return "1080p"
	}
	if sourceTierHeight >= 720 {
		if isHigh {
			return "720p_high"
		}
		return "720p"
	}
	return "480p"
}

type WatchStreamOption struct {
	Index    int    `json:"index"`
	Label    string `json:"label"`
	Language string `json:"language,omitempty"`
	Codec    string `json:"codec,omitempty"`
	IsText   bool   `json:"is_text,omitempty"`
}

type WatchCatalogItem struct {
	ItemID        string `json:"item_id"`
	Title         string `json:"title"`
	Kind          string `json:"kind"` // "Movie" | "Series"
	Year          int    `json:"year,omitempty"`
	DurationLabel string `json:"duration_label,omitempty"`
	Thumbnail     string `json:"thumbnail,omitempty"`
	Overview      string `json:"overview,omitempty"`
}

type WatchLibraryItem struct {
	ID             string `json:"id"`
	Name           string `json:"name"`
	CollectionType string `json:"collection_type,omitempty"`
}

type WatchCatalogSearchResult struct {
	Items      []WatchCatalogItem `json:"items"`
	TotalCount int                `json:"total_count"`
	StartIndex int                `json:"start_index"`
	Limit      int                `json:"limit"`
}

type WatchSeasonItem struct {
	SeasonID    string `json:"season_id"`
	SeriesID    string `json:"series_id"`
	Name        string `json:"name"`
	IndexNumber int    `json:"index_number"`
}

type WatchEpisodeItem struct {
	ItemID        string `json:"item_id"`
	SeriesID      string `json:"series_id"`
	SeasonID      string `json:"season_id"`
	Title         string `json:"title"`
	EpisodeCode   string `json:"episode_code"`
	DurationSec   int    `json:"duration_sec"`
	DurationLabel string `json:"duration_label,omitempty"`
	Thumbnail     string `json:"thumbnail,omitempty"`
	Overview      string `json:"overview,omitempty"`
}

type WatchItemPlaybackMeta struct {
	ItemID          string
	SeriesID        string
	SeasonID        string
	Title           string
	Subtitle        string
	Kind            string
	Year            int
	DurationSec     int
	DurationLabel   string
	Thumbnail       string
	Overview        string
	MediaSourceID   string
	SourceMaxHeight int
	AudioStreams    []WatchStreamOption
	SubtitleStreams []WatchStreamOption
}

func isRestrictedHostIP(ip net.IP) bool {
	if ip == nil {
		return true
	}
	if ip.IsLoopback() || ip.IsPrivate() || ip.IsLinkLocalUnicast() || ip.IsLinkLocalMulticast() || ip.IsUnspecified() || ip.IsMulticast() {
		return true
	}
	if v4 := ip.To4(); v4 != nil {
		// Block CGNAT 100.64.0.0/10
		if v4[0] == 100 && v4[1] >= 64 && v4[1] <= 127 {
			return true
		}
	}
	return false
}

// ValidateJellyfinBaseURL validates the configured Jellyfin URL and prevents SSRF into
// loopback or private host networks on user-created custom servers.
func ValidateJellyfinBaseURL(rawURL, serverID string) (string, error) {
	trimmed := strings.TrimSpace(rawURL)
	if trimmed == "" {
		return "", fmt.Errorf("Jellyfin nao configurado. Preencha URL e API Key nas configuracoes do plugin.")
	}
	parsed, err := url.Parse(trimmed)
	if err != nil || parsed.Hostname() == "" {
		return "", fmt.Errorf("URL do Jellyfin invalida")
	}
	scheme := strings.ToLower(parsed.Scheme)
	if scheme != "http" && scheme != "https" {
		return "", fmt.Errorf("URL do Jellyfin deve usar http ou https")
	}

	isOfficial := strings.TrimSpace(serverID) == "" || strings.EqualFold(strings.TrimSpace(serverID), "official")
	host := strings.ToLower(strings.TrimSpace(parsed.Hostname()))
	if !isOfficial {
		if scheme != "https" {
			return "", fmt.Errorf("Servidores customizados devem usar URL HTTPS externa")
		}
		if host == "localhost" || strings.HasSuffix(host, ".local") || strings.HasSuffix(host, ".internal") || strings.HasSuffix(host, ".localhost") {
			return "", fmt.Errorf("Enderecos locais/internos nao sao permitidos neste servidor")
		}
		if ip := net.ParseIP(host); ip != nil {
			if isRestrictedHostIP(ip) {
				return "", fmt.Errorf("IP privado ou local nao e permitido neste servidor")
			}
		} else if ips, lookupErr := net.LookupIP(host); lookupErr == nil && len(ips) > 0 {
			for _, resolvedIP := range ips {
				if isRestrictedHostIP(resolvedIP) {
					return "", fmt.Errorf("O dominio informado resolve para IP privado/local")
				}
			}
		}
	}

	parsed.RawQuery = ""
	parsed.Fragment = ""
	cleanPath := strings.TrimRight(parsed.Path, "/")
	parsed.Path = cleanPath
	return strings.TrimRight(parsed.String(), "/"), nil
}

type JellyfinClient struct {
	mu           sync.Mutex
	baseURL      string
	apiKey       string
	username     string
	deviceID     string
	pluginID     string
	serverID     string
	cachedUserID string
	cachedForKey string
	subCacheKey  string
	subCacheExt  string
	subCacheData []byte
	httpClient   *http.Client
}

func isValidJellyfinItemID(id string) bool {
	trimmed := strings.TrimSpace(id)
	if len(trimmed) == 0 || len(trimmed) > 80 {
		return false
	}
	for i := 0; i < len(trimmed); i++ {
		ch := trimmed[i]
		if (ch >= 'a' && ch <= 'z') || (ch >= 'A' && ch <= 'Z') || (ch >= '0' && ch <= '9') || ch == '_' || ch == '-' {
			continue
		}
		return false
	}
	return true
}

func newRandomHex(nBytes int) string {
	buf := make([]byte, nBytes)
	if _, err := rand.Read(buf); err != nil {
		return fmt.Sprintf("%x", time.Now().UnixNano())
	}
	return hex.EncodeToString(buf)
}

func newPlaySessionID() string {
	return "bw_" + newRandomHex(16)
}

func NewJellyfinClient() *JellyfinClient {
	return &JellyfinClient{
		deviceID:   "balburdia-watch-" + newRandomHex(6),
		httpClient: &http.Client{Timeout: 15 * time.Second},
	}
}

func (c *JellyfinClient) DeviceID() string {
	c.mu.Lock()
	defer c.mu.Unlock()
	if strings.TrimSpace(c.deviceID) == "" {
		c.deviceID = "balburdia-watch-" + newRandomHex(6)
	}
	return c.deviceID
}

func (c *JellyfinClient) SetProxyMeta(pluginID, serverID string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if cleanPlugin := strings.TrimSpace(pluginID); cleanPlugin != "" {
		c.pluginID = cleanPlugin
	}
	c.serverID = strings.TrimSpace(serverID)
}

func (c *JellyfinClient) Configure(baseURL, apiKey, username string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	cleanBase := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	cleanKey := strings.TrimSpace(apiKey)
	cleanUser := strings.TrimSpace(username)
	if c.baseURL != cleanBase || c.apiKey != cleanKey || c.username != cleanUser {
		c.cachedUserID = ""
		c.cachedForKey = ""
		c.subCacheKey = ""
		c.subCacheExt = ""
		c.subCacheData = nil
	}
	c.baseURL = cleanBase
	c.apiKey = cleanKey
	c.username = cleanUser
}

func (c *JellyfinClient) SnapshotAuth() (baseURL, apiKey, username string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.baseURL, c.apiKey, c.username
}

// buildJellyfinAuthHeader formats the standard Jellyfin MediaBrowser Authorization header.
func buildJellyfinAuthHeader(apiKey, deviceID string) string {
	cleanDev := strings.TrimSpace(deviceID)
	if cleanDev == "" {
		cleanDev = "balburdia-watch"
	}
	return fmt.Sprintf(
		`MediaBrowser Token="%s", Client="Balburdia Watch", Device="Balburdia", DeviceId="%s", Version="%s"`,
		strings.TrimSpace(apiKey),
		cleanDev,
		pluginVersion,
	)
}

func (c *JellyfinClient) doJSON(ctx context.Context, method, path string, out interface{}) error {
	baseURL, apiKey, _ := c.SnapshotAuth()
	if baseURL == "" || apiKey == "" {
		return fmt.Errorf("Jellyfin nao configurado. Preencha URL e API Key nas configuracoes do plugin.")
	}
	fullURL := baseURL + path
	req, err := http.NewRequestWithContext(ctx, method, fullURL, nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", buildJellyfinAuthHeader(apiKey, c.DeviceID()))
	req.Header.Set("X-MediaBrowser-Token", apiKey)
	req.Header.Set("X-Emby-Token", apiKey)
	req.Header.Set("Accept", "application/json")

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()

	body, err := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		log.Printf("[balburdia-watch] [jellyfin] HTTP %d em %s %s", resp.StatusCode, method, strings.Split(path, "?")[0])
		if resp.StatusCode == http.StatusUnauthorized {
			return fmt.Errorf("Jellyfin retornou HTTP 401 (verifique se a API Key foi gerada em Painel -> Chaves de API)")
		}
		msg := strings.TrimSpace(string(body))
		if len(msg) > 160 {
			msg = msg[:160] + "..."
		}
		if msg == "" {
			return fmt.Errorf("Jellyfin retornou HTTP %d", resp.StatusCode)
		}
		return fmt.Errorf("Jellyfin HTTP %d: %s", resp.StatusCode, msg)
	}
	if out != nil {
		if err := json.Unmarshal(body, out); err != nil {
			return fmt.Errorf("resposta JSON invalida do Jellyfin: %w", err)
		}
	}
	return nil
}

func (c *JellyfinClient) ResolveUserID(ctx context.Context) (string, error) {
	baseURL, apiKey, username := c.SnapshotAuth()
	if baseURL == "" || apiKey == "" {
		return "", fmt.Errorf("Jellyfin nao configurado. Preencha URL e API Key nas configuracoes do plugin.")
	}
	cacheKey := baseURL + "|" + username
	c.mu.Lock()
	if c.cachedUserID != "" && c.cachedForKey == cacheKey {
		uid := c.cachedUserID
		c.mu.Unlock()
		return uid, nil
	}
	c.mu.Unlock()

	var users []struct {
		ID     string `json:"Id"`
		Name   string `json:"Name"`
		Policy struct {
			IsDisabled bool `json:"IsDisabled"`
		} `json:"Policy"`
	}
	if err := c.doJSON(ctx, http.MethodGet, "/Users", &users); err != nil {
		return "", err
	}
	if len(users) == 0 {
		return "", fmt.Errorf("nenhum usuario encontrado no Jellyfin")
	}

	selectedID := ""
	if username != "" {
		for _, u := range users {
			if strings.EqualFold(strings.TrimSpace(u.Name), username) && !u.Policy.IsDisabled {
				selectedID = u.ID
				break
			}
		}
		if selectedID == "" {
			return "", fmt.Errorf("usuario %q nao encontrado ou desativado no Jellyfin", username)
		}
	} else {
		for _, u := range users {
			if !u.Policy.IsDisabled && u.ID != "" {
				selectedID = u.ID
				break
			}
		}
		if selectedID == "" {
			selectedID = users[0].ID
		}
	}

	c.mu.Lock()
	c.cachedUserID = selectedID
	c.cachedForKey = cacheKey
	c.mu.Unlock()
	return selectedID, nil
}

// BuildPosterURL returns a relative Balburdia proxy path without exposing the Jellyfin URL or API key.
func (c *JellyfinClient) BuildPosterURL(itemID string) string {
	cleanID := strings.TrimSpace(itemID)
	if !isValidJellyfinItemID(cleanID) {
		return ""
	}
	c.mu.Lock()
	baseURL := c.baseURL
	pluginID := strings.TrimSpace(c.pluginID)
	serverID := strings.TrimSpace(c.serverID)
	c.mu.Unlock()
	if baseURL == "" {
		return ""
	}
	if pluginID == "" {
		pluginID = pluginVersionFallbackID()
	}
	q := url.Values{}
	q.Set("item_id", cleanID)
	if serverID != "" {
		q.Set("server_id", serverID)
	}
	return fmt.Sprintf("/api/plugins/%s/poster?%s", url.PathEscape(pluginID), q.Encode())
}

func pluginVersionFallbackID() string {
	return "balburdia-watch"
}

// FetchPoster retrieves a poster image from Jellyfin using private auth headers without exposing URLs or API keys.
func (c *JellyfinClient) FetchPoster(ctx context.Context, itemID string) ([]byte, string, error) {
	cleanID := strings.TrimSpace(itemID)
	if !isValidJellyfinItemID(cleanID) {
		return nil, "", fmt.Errorf("item_id invalido")
	}
	baseURL, apiKey, _ := c.SnapshotAuth()
	if baseURL == "" || apiKey == "" {
		return nil, "", fmt.Errorf("Jellyfin nao configurado")
	}

	fullURL := fmt.Sprintf("%s/Items/%s/Images/Primary?maxWidth=320&quality=85", baseURL, url.PathEscape(cleanID))
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fullURL, nil)
	if err != nil {
		return nil, "", fmt.Errorf("requisicao de capa invalida")
	}
	req.Header.Set("Authorization", buildJellyfinAuthHeader(apiKey, c.DeviceID()))
	req.Header.Set("X-MediaBrowser-Token", apiKey)
	req.Header.Set("X-Emby-Token", apiKey)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, "", fmt.Errorf("falha ao buscar capa no Jellyfin")
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return nil, "", fmt.Errorf("Jellyfin retornou HTTP %d", resp.StatusCode)
	}

	const maxPosterBytes = 2 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxPosterBytes+1))
	if err != nil {
		return nil, "", fmt.Errorf("erro ao ler imagem da capa")
	}
	if len(data) == 0 || len(data) > maxPosterBytes {
		return nil, "", fmt.Errorf("tamanho de imagem invalido")
	}

	ct := strings.ToLower(strings.TrimSpace(strings.Split(resp.Header.Get("Content-Type"), ";")[0]))
	switch ct {
	case "image/jpeg", "image/png", "image/webp", "image/gif":
	default:
		ct = strings.ToLower(strings.TrimSpace(strings.Split(http.DetectContentType(data), ";")[0]))
		switch ct {
		case "image/jpeg", "image/png", "image/webp", "image/gif":
		default:
			return nil, "", fmt.Errorf("formato de imagem nao suportado")
		}
	}

	return data, ct, nil
}

func ticksToSec(ticks int64) int {
	if ticks <= 0 {
		return 0
	}
	return int(ticks / 10000000)
}

func formatWatchDuration(totalSec int) string {
	if totalSec <= 0 {
		return ""
	}
	h := totalSec / 3600
	m := (totalSec % 3600) / 60
	s := totalSec % 60
	if h > 0 {
		return fmt.Sprintf("%d:%02d:%02d", h, m, s)
	}
	return fmt.Sprintf("%02d:%02d", m, s)
}

func isWatchableCollectionType(collectionType string) bool {
	switch strings.ToLower(strings.TrimSpace(collectionType)) {
	case "music", "books", "audiobooks", "playlists", "livetv", "photos":
		return false
	default:
		return true
	}
}

func (c *JellyfinClient) GetLibraries(ctx context.Context) ([]WatchLibraryItem, error) {
	userID, err := c.ResolveUserID(ctx)
	if err != nil {
		return nil, err
	}

	var resp struct {
		Items []struct {
			ID             string `json:"Id"`
			Name           string `json:"Name"`
			CollectionType string `json:"CollectionType"`
		} `json:"Items"`
	}
	path := fmt.Sprintf("/Users/%s/Views", url.PathEscape(userID))
	if err := c.doJSON(ctx, http.MethodGet, path, &resp); err != nil {
		return nil, err
	}

	out := make([]WatchLibraryItem, 0, len(resp.Items))
	for _, it := range resp.Items {
		cleanID := strings.TrimSpace(it.ID)
		cleanName := strings.TrimSpace(it.Name)
		if !isValidJellyfinItemID(cleanID) || cleanName == "" {
			continue
		}
		if !isWatchableCollectionType(it.CollectionType) {
			continue
		}
		out = append(out, WatchLibraryItem{
			ID:             cleanID,
			Name:           cleanName,
			CollectionType: strings.ToLower(strings.TrimSpace(it.CollectionType)),
		})
	}
	return out, nil
}

func (c *JellyfinClient) SearchCatalogPage(ctx context.Context, query, libraryID, sortMode string, startIndex, limit int) (WatchCatalogSearchResult, error) {
	if startIndex < 0 {
		startIndex = 0
	}
	if limit <= 0 {
		limit = 20
	}
	if limit > 50 {
		limit = 50
	}

	res := WatchCatalogSearchResult{
		Items:      []WatchCatalogItem{},
		StartIndex: startIndex,
		Limit:      limit,
	}

	userID, err := c.ResolveUserID(ctx)
	if err != nil {
		return res, err
	}

	q := url.Values{}
	q.Set("IncludeItemTypes", "Movie,Series")
	q.Set("Recursive", "true")
	q.Set("StartIndex", strconv.Itoa(startIndex))
	q.Set("Limit", strconv.Itoa(limit))
	q.Set("Fields", "ProductionYear,RunTimeTicks,Overview")
	if cleanLib := strings.TrimSpace(libraryID); cleanLib != "" && isValidJellyfinItemID(cleanLib) {
		q.Set("ParentId", cleanLib)
	}
	if trimmed := strings.TrimSpace(query); trimmed != "" {
		q.Set("SearchTerm", trimmed)
		q.Set("SortBy", "SortName")
		q.Set("SortOrder", "Ascending")
	} else if strings.EqualFold(strings.TrimSpace(sortMode), "az") {
		q.Set("SortBy", "SortName")
		q.Set("SortOrder", "Ascending")
	} else {
		q.Set("SortBy", "DateCreated")
		q.Set("SortOrder", "Descending")
	}

	var resp struct {
		Items []struct {
			ID             string `json:"Id"`
			Name           string `json:"Name"`
			Type           string `json:"Type"`
			ProductionYear int    `json:"ProductionYear"`
			RunTimeTicks   int64  `json:"RunTimeTicks"`
			Overview       string `json:"Overview"`
		} `json:"Items"`
		TotalRecordCount int `json:"TotalRecordCount"`
	}
	path := fmt.Sprintf("/Users/%s/Items?%s", url.PathEscape(userID), q.Encode())
	if err := c.doJSON(ctx, http.MethodGet, path, &resp); err != nil {
		return res, err
	}

	out := make([]WatchCatalogItem, 0, len(resp.Items))
	for _, it := range resp.Items {
		durSec := ticksToSec(it.RunTimeTicks)
		kind := "Movie"
		if strings.EqualFold(it.Type, "Series") {
			kind = "Series"
		}
		out = append(out, WatchCatalogItem{
			ItemID:        it.ID,
			Title:         it.Name,
			Kind:          kind,
			Year:          it.ProductionYear,
			DurationLabel: formatWatchDuration(durSec),
			Thumbnail:     c.BuildPosterURL(it.ID),
			Overview:      it.Overview,
		})
	}
	res.Items = out
	if resp.TotalRecordCount > 0 {
		res.TotalCount = resp.TotalRecordCount
	} else {
		res.TotalCount = startIndex + len(out)
	}
	return res, nil
}

// PickRandomCatalogItem picks a random Movie or Series from Jellyfin (optionally scoped to a library).
// When more than one item is returned, it avoids repeating excludeItemID.
func (c *JellyfinClient) PickRandomCatalogItem(ctx context.Context, libraryID, excludeItemID string) (WatchCatalogItem, error) {
	userID, err := c.ResolveUserID(ctx)
	if err != nil {
		return WatchCatalogItem{}, err
	}

	q := url.Values{}
	q.Set("IncludeItemTypes", "Movie,Series")
	q.Set("Recursive", "true")
	q.Set("SortBy", "Random")
	q.Set("Limit", "10")
	q.Set("Fields", "ProductionYear,RunTimeTicks,Overview")
	if cleanLib := strings.TrimSpace(libraryID); cleanLib != "" && isValidJellyfinItemID(cleanLib) {
		q.Set("ParentId", cleanLib)
	}

	var resp struct {
		Items []struct {
			ID             string `json:"Id"`
			Name           string `json:"Name"`
			Type           string `json:"Type"`
			ProductionYear int    `json:"ProductionYear"`
			RunTimeTicks   int64  `json:"RunTimeTicks"`
			Overview       string `json:"Overview"`
		} `json:"Items"`
	}
	reqPath := fmt.Sprintf("/Users/%s/Items?%s", url.PathEscape(userID), q.Encode())
	if err := c.doJSON(ctx, http.MethodGet, reqPath, &resp); err != nil {
		return WatchCatalogItem{}, err
	}
	if len(resp.Items) == 0 {
		return WatchCatalogItem{}, fmt.Errorf("nenhum titulo encontrado no catalogo do Jellyfin")
	}

	candidates := make([]WatchCatalogItem, 0, len(resp.Items))
	exclude := strings.TrimSpace(excludeItemID)
	for _, it := range resp.Items {
		kind := "Movie"
		if strings.EqualFold(it.Type, "Series") {
			kind = "Series"
		}
		durSec := ticksToSec(it.RunTimeTicks)
		candidates = append(candidates, WatchCatalogItem{
			ItemID:        it.ID,
			Title:         it.Name,
			Kind:          kind,
			Year:          it.ProductionYear,
			DurationLabel: formatWatchDuration(durSec),
			Thumbnail:     c.BuildPosterURL(it.ID),
			Overview:      strings.TrimSpace(it.Overview),
		})
	}

	pool := candidates
	if exclude != "" && len(candidates) > 1 {
		filtered := make([]WatchCatalogItem, 0, len(candidates))
		for _, item := range candidates {
			if item.ItemID != exclude {
				filtered = append(filtered, item)
			}
		}
		if len(filtered) > 0 {
			pool = filtered
		}
	}

	idx := 0
	if len(pool) > 1 {
		if n, err := rand.Int(rand.Reader, big.NewInt(int64(len(pool)))); err == nil {
			idx = int(n.Int64())
		}
	}
	return pool[idx], nil
}

// ResolveFirstEpisodeOfSeries picks the first episode of the first regular season (index >= 1),
// skipping Season 0 (Specials) unless it is the only season available.
func (c *JellyfinClient) ResolveFirstEpisodeOfSeries(ctx context.Context, seriesID string) (WatchEpisodeItem, []WatchEpisodeItem, error) {
	seasons, err := c.GetSeasons(ctx, seriesID)
	seasonID := ""
	if err == nil && len(seasons) > 0 {
		chosenIdx := -1
		for i, s := range seasons {
			if s.IndexNumber >= 1 {
				if chosenIdx == -1 || s.IndexNumber < seasons[chosenIdx].IndexNumber {
					chosenIdx = i
				}
			}
		}
		if chosenIdx == -1 {
			chosenIdx = 0
		}
		seasonID = seasons[chosenIdx].SeasonID
	}

	eps, err := c.GetEpisodes(ctx, seriesID, seasonID)
	if err != nil {
		return WatchEpisodeItem{}, nil, err
	}
	if len(eps) == 0 && seasonID != "" {
		eps, err = c.GetEpisodes(ctx, seriesID, "")
		if err != nil {
			return WatchEpisodeItem{}, nil, err
		}
	}
	if len(eps) == 0 {
		return WatchEpisodeItem{}, nil, fmt.Errorf("nenhum episodio disponivel encontrado para esta serie")
	}
	return eps[0], eps[1:], nil
}

func (c *JellyfinClient) SearchCatalog(ctx context.Context, query string) ([]WatchCatalogItem, error) {
	res, err := c.SearchCatalogPage(ctx, query, "", "recent", 0, 20)
	if err != nil {
		return nil, err
	}
	return res.Items, nil
}

func (c *JellyfinClient) GetSeasons(ctx context.Context, seriesID string) ([]WatchSeasonItem, error) {
	userID, err := c.ResolveUserID(ctx)
	if err != nil {
		return nil, err
	}
	var resp struct {
		Items []struct {
			ID          string `json:"Id"`
			Name        string `json:"Name"`
			IndexNumber int    `json:"IndexNumber"`
		} `json:"Items"`
	}
	path := fmt.Sprintf("/Shows/%s/Seasons?userId=%s", url.PathEscape(seriesID), url.QueryEscape(userID))
	if err := c.doJSON(ctx, http.MethodGet, path, &resp); err != nil {
		return nil, err
	}
	out := make([]WatchSeasonItem, 0, len(resp.Items))
	for _, s := range resp.Items {
		name := strings.TrimSpace(s.Name)
		if name == "" {
			name = fmt.Sprintf("T%02d", s.IndexNumber)
		}
		out = append(out, WatchSeasonItem{
			SeasonID:    s.ID,
			SeriesID:    seriesID,
			Name:        name,
			IndexNumber: s.IndexNumber,
		})
	}
	return out, nil
}

func (c *JellyfinClient) GetEpisodes(ctx context.Context, seriesID, seasonID string) ([]WatchEpisodeItem, error) {
	userID, err := c.ResolveUserID(ctx)
	if err != nil {
		return nil, err
	}
	q := url.Values{}
	q.Set("userId", userID)
	if strings.TrimSpace(seasonID) != "" {
		q.Set("seasonId", seasonID)
	}
	q.Set("Fields", "RunTimeTicks,Overview")

	var resp struct {
		Items []struct {
			ID                string `json:"Id"`
			Name              string `json:"Name"`
			SeriesID          string `json:"SeriesId"`
			SeasonID          string `json:"SeasonId"`
			ParentIndexNumber int    `json:"ParentIndexNumber"`
			IndexNumber       int    `json:"IndexNumber"`
			RunTimeTicks      int64  `json:"RunTimeTicks"`
			Overview          string `json:"Overview"`
		} `json:"Items"`
	}
	path := fmt.Sprintf("/Shows/%s/Episodes?%s", url.PathEscape(seriesID), q.Encode())
	if err := c.doJSON(ctx, http.MethodGet, path, &resp); err != nil {
		return nil, err
	}

	out := make([]WatchEpisodeItem, 0, len(resp.Items))
	for _, ep := range resp.Items {
		durSec := ticksToSec(ep.RunTimeTicks)
		code := fmt.Sprintf("S%02dE%02d", max(1, ep.ParentIndexNumber), ep.IndexNumber)
		thumb := c.BuildPosterURL(ep.ID)
		if thumb == "" && ep.SeriesID != "" {
			thumb = c.BuildPosterURL(ep.SeriesID)
		}
		out = append(out, WatchEpisodeItem{
			ItemID:        ep.ID,
			SeriesID:      seriesID,
			SeasonID:      ep.SeasonID,
			Title:         ep.Name,
			EpisodeCode:   code,
			DurationSec:   durSec,
			DurationLabel: formatWatchDuration(durSec),
			Thumbnail:     thumb,
			Overview:      strings.TrimSpace(ep.Overview),
		})
	}
	return out, nil
}

func (c *JellyfinClient) GetItemPlaybackMeta(ctx context.Context, itemID string) (WatchItemPlaybackMeta, error) {
	userID, err := c.ResolveUserID(ctx)
	if err != nil {
		return WatchItemPlaybackMeta{}, err
	}

	var item struct {
		ID                string `json:"Id"`
		Name              string `json:"Name"`
		Type              string `json:"Type"`
		SeriesName        string `json:"SeriesName"`
		SeriesID          string `json:"SeriesId"`
		SeasonID          string `json:"SeasonId"`
		ParentIndexNumber int    `json:"ParentIndexNumber"`
		IndexNumber       int    `json:"IndexNumber"`
		ProductionYear    int    `json:"ProductionYear"`
		RunTimeTicks      int64  `json:"RunTimeTicks"`
		Overview          string `json:"Overview"`
	}
	itemPath := fmt.Sprintf("/Users/%s/Items/%s", url.PathEscape(userID), url.PathEscape(itemID))
	if err := c.doJSON(ctx, http.MethodGet, itemPath, &item); err != nil {
		return WatchItemPlaybackMeta{}, err
	}

	var pb struct {
		MediaSources []struct {
			ID           string `json:"Id"`
			MediaStreams []struct {
				Index                int    `json:"Index"`
				Type                 string `json:"Type"` // Audio | Subtitle | Video
				Language             string `json:"Language"`
				DisplayTitle         string `json:"DisplayTitle"`
				Title                string `json:"Title"`
				Codec                string `json:"Codec"`
				Width                int    `json:"Width"`
				Height               int    `json:"Height"`
				IsTextSubtitleStream bool   `json:"IsTextSubtitleStream"`
			} `json:"MediaStreams"`
		} `json:"MediaSources"`
	}
	pbPath := fmt.Sprintf("/Items/%s/PlaybackInfo?userId=%s", url.PathEscape(itemID), url.QueryEscape(userID))
	_ = c.doJSON(ctx, http.MethodGet, pbPath, &pb)

	durSec := ticksToSec(item.RunTimeTicks)
	title := strings.TrimSpace(item.Name)
	subtitle := ""
	thumb := c.BuildPosterURL(item.ID)

	if strings.EqualFold(item.Type, "Episode") {
		code := fmt.Sprintf("S%02dE%02d", max(1, item.ParentIndexNumber), item.IndexNumber)
		if item.SeriesName != "" {
			title = fmt.Sprintf("%s - %s", item.SeriesName, item.Name)
		}
		subtitle = code
		if item.SeriesID != "" {
			thumb = c.BuildPosterURL(item.SeriesID)
		}
	}

	meta := WatchItemPlaybackMeta{
		ItemID:        item.ID,
		SeriesID:      item.SeriesID,
		SeasonID:      item.SeasonID,
		Title:         title,
		Subtitle:      subtitle,
		Kind:          item.Type,
		Year:          item.ProductionYear,
		DurationSec:   durSec,
		DurationLabel: formatWatchDuration(durSec),
		Thumbnail:     thumb,
		Overview:      strings.TrimSpace(item.Overview),
	}

	if len(pb.MediaSources) > 0 {
		ms := pb.MediaSources[0]
		meta.MediaSourceID = ms.ID
		for _, st := range ms.MediaStreams {
			label := strings.TrimSpace(st.DisplayTitle)
			if label == "" {
				label = strings.TrimSpace(st.Title)
			}
			if label == "" {
				lang := strings.ToUpper(strings.TrimSpace(st.Language))
				if lang == "" {
					lang = "Track"
				}
				label = fmt.Sprintf("%s (%s)", lang, st.Codec)
			}
			codecLower := strings.ToLower(strings.TrimSpace(st.Codec))
			opt := WatchStreamOption{
				Index:    st.Index,
				Label:    label,
				Language: strings.ToLower(strings.TrimSpace(st.Language)),
				Codec:    codecLower,
			}
			if strings.EqualFold(st.Type, "Video") {
				tier := effectiveSourceTierHeight(st.Width, st.Height)
				if tier > meta.SourceMaxHeight {
					meta.SourceMaxHeight = tier
				}
			} else if strings.EqualFold(st.Type, "Audio") {
				meta.AudioStreams = append(meta.AudioStreams, opt)
			} else if strings.EqualFold(st.Type, "Subtitle") {
				opt.IsText = isTextSubtitleCodec(codecLower, st.IsTextSubtitleStream)
				meta.SubtitleStreams = append(meta.SubtitleStreams, opt)
			}
		}
	}

	return meta, nil
}

// StopActiveEncoding terminates an active transcode job on Jellyfin for this device/session.
func (c *JellyfinClient) StopActiveEncoding(ctx context.Context, playSessionID string) {
	if strings.TrimSpace(playSessionID) == "" {
		return
	}
	q := url.Values{}
	q.Set("deviceId", c.DeviceID())
	q.Set("playSessionId", strings.TrimSpace(playSessionID))
	_ = c.doJSON(ctx, http.MethodDelete, "/Videos/ActiveEncodings?"+q.Encode(), nil)
}

// BuildTranscodeStreamURL builds a Jellyfin transcoding MKV stream URL without placing api_key
// in query parameters (the X-Emby-Token header is passed privately to FFmpeg).
func BuildTranscodeStreamURL(
	baseURL, itemID, mediaSourceID, quality string,
	fps, audioIdx, subIdx, startSec int,
	playSessionID, deviceID string,
) string {
	cleanBase := strings.TrimRight(strings.TrimSpace(baseURL), "/")
	_, prof := resolveQualityProfile(quality)
	if fps != 30 {
		fps = 24
	}
	if startSec < 0 {
		startSec = 0
	}

	q := url.Values{}
	q.Set("Static", "false")
	q.Set("CopyTimestamps", "false")
	if strings.TrimSpace(mediaSourceID) != "" {
		q.Set("MediaSourceId", strings.TrimSpace(mediaSourceID))
	}
	if strings.TrimSpace(deviceID) != "" {
		q.Set("DeviceId", strings.TrimSpace(deviceID))
	}
	q.Set("VideoCodec", "h264")
	q.Set("AudioCodec", "opus")
	q.Set("AudioSampleRate", "48000")
	q.Set("AudioBitrate", "192000")
	q.Set("MaxHeight", strconv.Itoa(prof.MaxHeight))
	q.Set("VideoBitrate", strconv.Itoa(prof.VideoBitrate))
	q.Set("MaxFramerate", strconv.Itoa(fps))
	q.Set("TranscodingMaxAudioChannels", "2")
	if audioIdx >= 0 {
		q.Set("AudioStreamIndex", strconv.Itoa(audioIdx))
	}
	if subIdx >= 0 {
		q.Set("SubtitleStreamIndex", strconv.Itoa(subIdx))
		q.Set("SubtitleMethod", "Encode")
	}
	if startSec > 0 {
		ticks := int64(startSec) * 10000000
		q.Set("StartTimeTicks", strconv.FormatInt(ticks, 10))
	}
	if strings.TrimSpace(playSessionID) != "" {
		q.Set("PlaySessionId", strings.TrimSpace(playSessionID))
	}

	return fmt.Sprintf("%s/Videos/%s/stream.mkv?%s", cleanBase, url.PathEscape(strings.TrimSpace(itemID)), q.Encode())
}

func isTextSubtitleCodec(codec string, isTextFlag bool) bool {
	if isTextFlag {
		return true
	}
	switch strings.ToLower(strings.TrimSpace(codec)) {
	case "srt", "subrip", "ass", "ssa", "webvtt", "vtt", "mov_text", "text", "smi", "sami", "ttml", "dfxp", "tx3g":
		return true
	case "pgssub", "hdmv_pgs_subtitle", "dvdsub", "dvd_subtitle", "dvbsub", "dvb_subtitle", "xsub":
		return false
	default:
		return false
	}
}

func (c *JellyfinClient) fetchSubtitleExt(ctx context.Context, baseURL, apiKey, itemID, mediaSourceID string, subIdx int, ext string) ([]byte, error) {
	fullURL := fmt.Sprintf(
		"%s/Videos/%s/%s/Subtitles/%d/0/Stream.%s",
		baseURL,
		url.PathEscape(itemID),
		url.PathEscape(mediaSourceID),
		subIdx,
		url.PathEscape(ext),
	)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, fullURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Authorization", buildJellyfinAuthHeader(apiKey, c.DeviceID()))
	req.Header.Set("X-MediaBrowser-Token", apiKey)
	req.Header.Set("X-Emby-Token", apiKey)

	resp, err := c.httpClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("Jellyfin subtitle HTTP %d", resp.StatusCode)
	}
	const maxSubtitleBytes = 8 << 20
	data, err := io.ReadAll(io.LimitReader(resp.Body, maxSubtitleBytes+1))
	if err != nil {
		return nil, err
	}
	if len(data) == 0 || len(data) > maxSubtitleBytes {
		return nil, fmt.Errorf("tamanho de legenda invalido")
	}
	return data, nil
}

// DownloadSubtitle fetches a text subtitle track from Jellyfin with a 1-entry cache
// so repeated pauses and seeks never re-download or trigger Jellyfin's slow burn-in seek.
func (c *JellyfinClient) DownloadSubtitle(ctx context.Context, itemID, mediaSourceID string, subIdx int, codec string) ([]byte, string, error) {
	cleanItem := strings.TrimSpace(itemID)
	if !isValidJellyfinItemID(cleanItem) {
		return nil, "", fmt.Errorf("item_id invalido")
	}
	if subIdx < 0 {
		return nil, "", fmt.Errorf("indice de legenda invalido")
	}
	cleanSource := strings.TrimSpace(mediaSourceID)
	if cleanSource == "" {
		cleanSource = cleanItem
	}
	cleanCodec := strings.ToLower(strings.TrimSpace(codec))
	cacheKey := fmt.Sprintf("%s|%s|%d|%s", cleanItem, cleanSource, subIdx, cleanCodec)

	c.mu.Lock()
	if c.subCacheKey == cacheKey && len(c.subCacheData) > 0 && c.subCacheExt != "" {
		cached := make([]byte, len(c.subCacheData))
		copy(cached, c.subCacheData)
		ext := c.subCacheExt
		c.mu.Unlock()
		return cached, ext, nil
	}
	c.mu.Unlock()

	baseURL, apiKey, _ := c.SnapshotAuth()
	if baseURL == "" || apiKey == "" {
		return nil, "", fmt.Errorf("Jellyfin nao configurado")
	}

	preferredExt := "srt"
	if cleanCodec == "ass" || cleanCodec == "ssa" {
		preferredExt = "ass"
	}

	data, err := c.fetchSubtitleExt(ctx, baseURL, apiKey, cleanItem, cleanSource, subIdx, preferredExt)
	usedExt := preferredExt
	if err != nil && preferredExt == "ass" {
		data, err = c.fetchSubtitleExt(ctx, baseURL, apiKey, cleanItem, cleanSource, subIdx, "srt")
		usedExt = "srt"
	}
	if err != nil {
		return nil, "", err
	}

	stored := make([]byte, len(data))
	copy(stored, data)
	c.mu.Lock()
	c.subCacheKey = cacheKey
	c.subCacheExt = usedExt
	c.subCacheData = stored
	c.mu.Unlock()

	return data, usedExt, nil
}

// shiftSubtitleData normalizes BOM/newlines and shifts subtitle timestamps backward by startSec
// so local FFmpeg libass burn-in stays synchronized when Jellyfin seeks with StartTimeTicks > 0.
func shiftSubtitleData(data []byte, ext string, startSec int) ([]byte, bool) {
	if len(data) == 0 {
		return nil, false
	}
	data = stripUTF8BOM(data)
	text := strings.ReplaceAll(string(data), "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	if strings.TrimSpace(text) == "" {
		return nil, false
	}
	if startSec <= 0 {
		return []byte(text), true
	}
	switch strings.ToLower(strings.TrimSpace(ext)) {
	case "ass", "ssa":
		return shiftASSSubtitles(text, startSec)
	default:
		return shiftSRTSubtitles(text, startSec)
	}
}

func stripUTF8BOM(data []byte) []byte {
	if len(data) >= 3 && data[0] == 0xEF && data[1] == 0xBB && data[2] == 0xBF {
		return data[3:]
	}
	return data
}

func parseASSTimestampCs(s string) (int64, bool) {
	trimmed := strings.TrimSpace(s)
	parts := strings.Split(trimmed, ":")
	if len(parts) != 3 {
		return 0, false
	}
	h, err1 := strconv.ParseInt(parts[0], 10, 64)
	m, err2 := strconv.ParseInt(parts[1], 10, 64)
	secParts := strings.SplitN(parts[2], ".", 2)
	if err1 != nil || err2 != nil || len(secParts) != 2 {
		return 0, false
	}
	sec, err3 := strconv.ParseInt(secParts[0], 10, 64)
	csStr := secParts[1]
	if len(csStr) > 2 {
		csStr = csStr[:2]
	} else if len(csStr) == 1 {
		csStr += "0"
	}
	cs, err4 := strconv.ParseInt(csStr, 10, 64)
	if err3 != nil || err4 != nil {
		return 0, false
	}
	return ((h*60+m)*60+sec)*100 + cs, true
}

func formatASSTimestampCs(cs int64) string {
	if cs < 0 {
		cs = 0
	}
	h := cs / 360000
	rem := cs % 360000
	m := rem / 6000
	rem %= 6000
	s := rem / 100
	c := rem % 100
	return fmt.Sprintf("%d:%02d:%02d.%02d", h, m, s, c)
}

func shiftASSSubtitles(text string, startSec int) ([]byte, bool) {
	offsetCs := int64(startSec) * 100
	lines := strings.Split(text, "\n")
	out := make([]string, 0, len(lines))
	inEvents := false
	startCol := 1
	endCol := 2
	kept := 0

	for _, line := range lines {
		trimmed := strings.TrimSpace(line)
		if strings.HasPrefix(trimmed, "[") && strings.HasSuffix(trimmed, "]") {
			inEvents = strings.EqualFold(trimmed, "[Events]")
			out = append(out, line)
			continue
		}
		if inEvents {
			if strings.HasPrefix(trimmed, "Format:") {
				fields := strings.Split(strings.TrimPrefix(trimmed, "Format:"), ",")
				foundStart, foundEnd := -1, -1
				for i, f := range fields {
					name := strings.ToLower(strings.TrimSpace(f))
					if name == "start" {
						foundStart = i
					} else if name == "end" {
						foundEnd = i
					}
				}
				if foundStart >= 0 && foundEnd >= 0 {
					startCol = foundStart
					endCol = foundEnd
				}
				out = append(out, line)
				continue
			}
			if strings.HasPrefix(trimmed, "Dialogue:") {
				prefixLen := strings.Index(line, ":") + 1
				rawPrefix := line[:prefixLen]
				rest := line[prefixLen:]
				leadSpace := ""
				if strings.HasPrefix(rest, " ") {
					leadSpace = " "
					rest = rest[1:]
				}
				maxCol := max(startCol, endCol)
				parts := strings.SplitN(rest, ",", maxCol+2)
				if len(parts) > maxCol {
					startCs, ok1 := parseASSTimestampCs(parts[startCol])
					endCs, ok2 := parseASSTimestampCs(parts[endCol])
					if ok1 && ok2 {
						newStart := startCs - offsetCs
						newEnd := endCs - offsetCs
						if newEnd <= 0 {
							continue
						}
						if newStart < 0 {
							newStart = 0
						}
						parts[startCol] = formatASSTimestampCs(newStart)
						parts[endCol] = formatASSTimestampCs(newEnd)
						kept++
						out = append(out, rawPrefix+leadSpace+strings.Join(parts, ","))
						continue
					}
				}
			}
		}
		out = append(out, line)
	}

	if kept == 0 {
		return nil, false
	}
	return []byte(strings.Join(out, "\n")), true
}

func parseSRTTimestampMs(s string) (int64, bool) {
	trimmed := strings.TrimSpace(s)
	normalized := strings.Replace(trimmed, ".", ",", 1)
	parts := strings.Split(normalized, ":")
	if len(parts) != 3 {
		return 0, false
	}
	h, err1 := strconv.ParseInt(parts[0], 10, 64)
	m, err2 := strconv.ParseInt(parts[1], 10, 64)
	secParts := strings.SplitN(parts[2], ",", 2)
	if err1 != nil || err2 != nil || len(secParts) != 2 {
		return 0, false
	}
	sec, err3 := strconv.ParseInt(secParts[0], 10, 64)
	msStr := secParts[1]
	for len(msStr) < 3 {
		msStr += "0"
	}
	if len(msStr) > 3 {
		msStr = msStr[:3]
	}
	ms, err4 := strconv.ParseInt(msStr, 10, 64)
	if err3 != nil || err4 != nil {
		return 0, false
	}
	return ((h*60+m)*60+sec)*1000 + ms, true
}

func formatSRTTimestampMs(ms int64) string {
	if ms < 0 {
		ms = 0
	}
	h := ms / 3600000
	rem := ms % 3600000
	m := rem / 60000
	rem %= 60000
	s := rem / 1000
	milli := rem % 1000
	return fmt.Sprintf("%02d:%02d:%02d,%03d", h, m, s, milli)
}

func shiftSRTSubtitles(text string, startSec int) ([]byte, bool) {
	offsetMs := int64(startSec) * 1000
	blocks := strings.Split(text, "\n\n")
	var out []string
	cueNum := 0

	for _, block := range blocks {
		trimmedBlock := strings.TrimSpace(block)
		if trimmedBlock == "" {
			continue
		}
		lines := strings.Split(trimmedBlock, "\n")
		timingIdx := -1
		for i, l := range lines {
			if strings.Contains(l, "-->") {
				timingIdx = i
				break
			}
		}
		if timingIdx < 0 {
			continue
		}
		sides := strings.SplitN(lines[timingIdx], "-->", 2)
		if len(sides) != 2 {
			continue
		}
		startMs, ok1 := parseSRTTimestampMs(sides[0])
		endFields := strings.Fields(strings.TrimSpace(sides[1]))
		if !ok1 || len(endFields) == 0 {
			continue
		}
		endMs, ok2 := parseSRTTimestampMs(endFields[0])
		if !ok2 {
			continue
		}
		newStart := startMs - offsetMs
		newEnd := endMs - offsetMs
		if newEnd <= 0 {
			continue
		}
		if newStart < 0 {
			newStart = 0
		}

		trailing := ""
		if len(endFields) > 1 {
			trailing = " " + strings.Join(endFields[1:], " ")
		}
		cueNum++
		rebuilt := make([]string, 0, len(lines)+1)
		rebuilt = append(rebuilt, strconv.Itoa(cueNum))
		rebuilt = append(rebuilt, fmt.Sprintf("%s --> %s%s", formatSRTTimestampMs(newStart), formatSRTTimestampMs(newEnd), trailing))
		if timingIdx+1 < len(lines) {
			rebuilt = append(rebuilt, lines[timingIdx+1:]...)
		}
		out = append(out, strings.Join(rebuilt, "\n"))
	}

	if cueNum == 0 {
		return nil, false
	}
	return []byte(strings.Join(out, "\n\n") + "\n"), true
}

