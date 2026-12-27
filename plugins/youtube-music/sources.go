package main

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"path"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	sourceYouTube    = "youtube"
	sourceSpotify    = "spotify"
	sourceDeezer     = "deezer"
	sourceAppleMusic = "apple_music"
	sourceSoundCloud = "soundcloud"
	sourceBandcamp   = "bandcamp"
	sourceDirect     = "direct"

	sourceUserAgent = "Mozilla/5.0 (Windows NT 10.0; Win64; x64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0.0.0 Safari/537.36"
	maxSourceBody   = 4 << 20 // 4 MiB
)

var (
	deezerAPIBase    = "https://api.deezer.com"
	spotifyBase      = "https://open.spotify.com"
	itunesLookupBase = "https://itunes.apple.com"
	sourceHTTPClient = &http.Client{Timeout: 12 * time.Second}

	spotifyThumbCacheMu sync.RWMutex
	spotifyThumbCache   = make(map[string]string)

	reSpotifyPath     = regexp.MustCompile(`(?i)(?:/intl-[a-z0-9-]+)?/(track|album|playlist)/([a-z0-9]+)`)
	reDeezerPath      = regexp.MustCompile(`(?i)(?:/[a-z]{2}(?:-[a-z]{2})?)?/(track|album|playlist)/(\d+)`)
	reAppleCountry    = regexp.MustCompile(`(?i)^/([a-z]{2})/`)
	reAppleSongPath   = regexp.MustCompile(`(?i)/song/[^/]+/(\d+)`)
	reAppleAlbumPath  = regexp.MustCompile(`(?i)/album/[^/]+/(\d+)`)
	reApplePlaylistID = regexp.MustCompile(`(?i)/playlist/[^/]+/(pl\.[a-z0-9._-]+)`)
	reNextDataScript  = regexp.MustCompile(`(?is)<script[^>]*id="__NEXT_DATA__"[^>]*>(.*?)</script>`)
	reLDJSONScript    = regexp.MustCompile(`(?is)<script[^>]*type="application/ld\+json"[^>]*>(.*?)</script>`)
	reSerializedData  = regexp.MustCompile(`(?is)<script[^>]*id="serialized-server-data"[^>]*>(.*?)</script>`)
	reISO8601Duration = regexp.MustCompile(`(?i)^PT(?:(\d+)H)?(?:(\d+)M)?(?:(\d+(?:\.\d+)?)S)?$`)
	reItunesThumbSize = regexp.MustCompile(`\d+x\d+bb`)
)

var directAudioExts = map[string]bool{
	".mp3":  true,
	".ogg":  true,
	".opus": true,
	".aac":  true,
	".m4a":  true,
	".flac": true,
	".wav":  true,
	".weba": true,
	".m3u8": true,
	".pls":  true,
}

var negativeTitleMarkers = []struct {
	term    string
	penalty int
}{
	{"live", 35},
	{"ao vivo", 35},
	{"concert", 35},
	{"show completo", 35},
	{"cover", 45},
	{"remix", 35},
	{"karaoke", 45},
	{"instrumental", 45},
	{"slowed", 45},
	{"reverb", 45},
	{"sped up", 45},
	{"nightcore", 45},
	{"8d", 45},
	{"1 hour", 60},
	{"10 hours", 60},
	{"1 hora", 60},
}

type ytSearchCandidate struct {
	ID          string
	Title       string
	Channel     string
	Uploader    string
	DurationSec int
	URL         string
	Thumbnail   string
}

func hostMatches(host, domain string) bool {
	h := strings.ToLower(strings.TrimSpace(host))
	d := strings.ToLower(strings.TrimSpace(domain))
	return h == d || strings.HasSuffix(h, "."+d)
}

func isHTTPURL(raw string) bool {
	lower := strings.ToLower(strings.TrimSpace(raw))
	return strings.HasPrefix(lower, "http://") || strings.HasPrefix(lower, "https://")
}

func isYouTubeHost(host string) bool {
	return hostMatches(host, "youtube.com") ||
		hostMatches(host, "youtu.be") ||
		hostMatches(host, "youtube-nocookie.com")
}

func isYouTubeTarget(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return false
	}
	lower := strings.ToLower(trimmed)
	if strings.HasPrefix(lower, "ytsearch") {
		return true
	}
	if !isHTTPURL(trimmed) {
		return true
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return false
	}
	return isYouTubeHost(u.Hostname())
}

func isShortMusicHost(host string) bool {
	return hostMatches(host, "spotify.link") ||
		hostMatches(host, "spotify.app.link") ||
		hostMatches(host, "spoti.fi") ||
		hostMatches(host, "deezer.page.link") ||
		hostMatches(host, "dzr.page.link") ||
		hostMatches(host, "on.soundcloud.com")
}

func expandShortMusicURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if !isHTTPURL(trimmed) {
		return trimmed
	}
	u, err := url.Parse(trimmed)
	if err != nil || !isShortMusicHost(u.Hostname()) {
		return trimmed
	}

	client := &http.Client{
		Timeout: 8 * time.Second,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= 10 {
				return fmt.Errorf("too many redirects")
			}
			scheme := strings.ToLower(req.URL.Scheme)
			if scheme != "http" && scheme != "https" {
				return fmt.Errorf("unsupported redirect scheme")
			}
			return nil
		},
	}

	req, err := http.NewRequest(http.MethodGet, trimmed, nil)
	if err != nil {
		return trimmed
	}
	req.Header.Set("User-Agent", sourceUserAgent)

	resp, err := client.Do(req)
	if err != nil {
		return trimmed
	}
	defer resp.Body.Close()
	if resp.Request != nil && resp.Request.URL != nil {
		final := resp.Request.URL.String()
		if isHTTPURL(final) {
			return final
		}
	}
	return trimmed
}

func isDirectAudioStreamURL(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if !isHTTPURL(trimmed) {
		return false
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return false
	}
	if isYouTubeHost(u.Hostname()) {
		return false
	}
	ext := strings.ToLower(path.Ext(u.Path))
	return directAudioExts[ext]
}

func isAudioContentType(ct string) bool {
	lower := strings.ToLower(strings.TrimSpace(ct))
	if idx := strings.Index(lower, ";"); idx >= 0 {
		lower = strings.TrimSpace(lower[:idx])
	}
	if strings.HasPrefix(lower, "audio/") {
		return true
	}
	switch lower {
	case "application/ogg",
		"application/vnd.apple.mpegurl",
		"application/x-mpegurl":
		return true
	}
	return false
}

func probeDirectAudioContentType(raw string) (bool, string) {
	trimmed := strings.TrimSpace(raw)
	if !isHTTPURL(trimmed) {
		return false, ""
	}
	u, err := url.Parse(trimmed)
	if err != nil || isYouTubeHost(u.Hostname()) {
		return false, ""
	}

	client := &http.Client{Timeout: 5 * time.Second}
	tryReq := func(method string, rangeHdr string) (bool, string, int) {
		req, err := http.NewRequest(method, trimmed, nil)
		if err != nil {
			return false, "", 0
		}
		req.Header.Set("User-Agent", sourceUserAgent)
		req.Header.Set("Icy-MetaData", "1")
		if rangeHdr != "" {
			req.Header.Set("Range", rangeHdr)
		}
		resp, err := client.Do(req)
		if err != nil {
			return false, "", 0
		}
		defer resp.Body.Close()
		ct := resp.Header.Get("Content-Type")
		icyName := strings.TrimSpace(resp.Header.Get("icy-name"))
		if resp.StatusCode >= 200 && resp.StatusCode < 300 && isAudioContentType(ct) {
			return true, icyName, resp.StatusCode
		}
		return false, icyName, resp.StatusCode
	}

	ok, icy, status := tryReq(http.MethodHead, "")
	if ok {
		return true, icy
	}
	if status == http.StatusMethodNotAllowed || status == http.StatusForbidden || status == http.StatusBadRequest || status == 0 {
		ok2, icy2, _ := tryReq(http.MethodGet, "bytes=0-0")
		if ok2 {
			if icy2 != "" {
				return true, icy2
			}
			return true, icy
		}
	}
	return false, ""
}

func detectMusicSource(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if !isHTTPURL(trimmed) {
		return sourceYouTube
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return ""
	}
	host := strings.ToLower(u.Hostname())
	switch {
	case isYouTubeHost(host):
		return sourceYouTube
	case hostMatches(host, "open.spotify.com"):
		return sourceSpotify
	case hostMatches(host, "deezer.com"):
		return sourceDeezer
	case hostMatches(host, "music.apple.com"):
		return sourceAppleMusic
	case hostMatches(host, "soundcloud.com"):
		return sourceSoundCloud
	case hostMatches(host, "bandcamp.com"):
		return sourceBandcamp
	case isDirectAudioStreamURL(trimmed):
		return sourceDirect
	default:
		return ""
	}
}

func isSoundCloudOrBandcampPlaylist(raw string) bool {
	trimmed := strings.TrimSpace(raw)
	if !isHTTPURL(trimmed) {
		return false
	}
	u, err := url.Parse(trimmed)
	if err != nil {
		return false
	}
	host := strings.ToLower(u.Hostname())
	p := strings.ToLower(u.Path)
	if hostMatches(host, "soundcloud.com") && strings.Contains(p, "/sets/") {
		return true
	}
	if hostMatches(host, "bandcamp.com") && strings.HasPrefix(p, "/album/") {
		return true
	}
	return false
}

func cleanText(s string) string {
	s = strings.ReplaceAll(s, "\u00a0", " ")
	return strings.TrimSpace(s)
}

func buildLazySearchQuery(title, artist string) string {
	t := cleanText(title)
	a := cleanText(artist)
	if a == "" {
		return t
	}
	if t == "" {
		return a
	}
	if strings.Contains(strings.ToLower(t), strings.ToLower(a)) {
		return t
	}
	return a + " - " + t
}

func buildDirectStreamTrack(rawURL, requestedBy, icyName string) QueueTrack {
	title := cleanText(icyName)
	artist := "Stream Direto"
	if u, err := url.Parse(rawURL); err == nil {
		if host := strings.TrimPrefix(strings.ToLower(u.Hostname()), "www."); host != "" {
			artist = host
		}
		if title == "" {
			base := path.Base(u.Path)
			if ext := path.Ext(base); ext != "" {
				base = strings.TrimSuffix(base, ext)
			}
			if decoded, decErr := url.PathUnescape(base); decErr == nil {
				base = decoded
			}
			base = strings.ReplaceAll(base, "_", " ")
			base = strings.TrimSpace(base)
			if base != "" && base != "." && base != "/" {
				title = base
			} else {
				title = artist
			}
		}
	}
	if title == "" {
		title = "Audio Stream"
	}
	return QueueTrack{
		Title:         title,
		Artist:        artist,
		DurationSec:   0,
		DurationLabel: "LIVE",
		Thumbnail:     "",
		URL:           rawURL,
		RequestedBy:   requestedBy,
		Source:        sourceDirect,
		DirectAudio:   true,
	}
}

func fetchSourceBytes(targetURL string) ([]byte, error) {
	req, err := http.NewRequest(http.MethodGet, targetURL, nil)
	if err != nil {
		return nil, err
	}
	req.Header.Set("User-Agent", sourceUserAgent)
	req.Header.Set("Accept-Language", "en-US,en;q=0.9,pt-BR;q=0.8")
	resp, err := sourceHTTPClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return nil, fmt.Errorf("HTTP %d ao acessar %s", resp.StatusCode, targetURL)
	}
	return io.ReadAll(io.LimitReader(resp.Body, maxSourceBody))
}

func resolveDeezerURL(rawURL, requestedBy string, maxItems int) ([]QueueTrack, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("link do Deezer invalido")
	}
	m := reDeezerPath.FindStringSubmatch(u.Path)
	if len(m) < 3 {
		return nil, fmt.Errorf("link do Deezer nao suportado (use track, album ou playlist)")
	}
	kind := strings.ToLower(m[1])
	id := m[2]
	if maxItems < 1 {
		maxItems = 150
	}

	type dzArtist struct {
		Name string `json:"name"`
	}
	type dzAlbum struct {
		CoverBig    string `json:"cover_big"`
		CoverMedium string `json:"cover_medium"`
		Cover       string `json:"cover"`
	}
	type dzError struct {
		Message string `json:"message"`
	}
	type dzTrack struct {
		Title    string   `json:"title"`
		Duration int      `json:"duration"`
		Artist   dzArtist `json:"artist"`
		Album    dzAlbum  `json:"album"`
		Error    *dzError `json:"error"`
	}

	pickCover := func(a dzAlbum) string {
		if a.CoverBig != "" {
			return a.CoverBig
		}
		if a.CoverMedium != "" {
			return a.CoverMedium
		}
		return a.Cover
	}

	makeTrack := func(t dzTrack, fallbackArtist, fallbackCover string) QueueTrack {
		artist := cleanText(t.Artist.Name)
		if artist == "" {
			artist = cleanText(fallbackArtist)
		}
		if artist == "" {
			artist = "Deezer"
		}
		thumb := pickCover(t.Album)
		if thumb == "" {
			thumb = fallbackCover
		}
		title := cleanText(t.Title)
		return QueueTrack{
			Title:         title,
			Artist:        artist,
			DurationSec:   t.Duration,
			DurationLabel: formatDuration(t.Duration),
			Thumbnail:     thumb,
			URL:           "",
			RequestedBy:   requestedBy,
			Source:        sourceDeezer,
			SearchQuery:   buildLazySearchQuery(title, artist),
		}
	}

	base := strings.TrimRight(deezerAPIBase, "/")

	if kind == "track" {
		body, err := fetchSourceBytes(fmt.Sprintf("%s/track/%s", base, id))
		if err != nil {
			return nil, fmt.Errorf("falha ao consultar Deezer: %w", err)
		}
		var tr dzTrack
		if err := json.Unmarshal(body, &tr); err != nil {
			return nil, fmt.Errorf("resposta invalida do Deezer: %w", err)
		}
		if tr.Error != nil {
			return nil, fmt.Errorf("Deezer: %s", tr.Error.Message)
		}
		if cleanText(tr.Title) == "" {
			return nil, fmt.Errorf("faixa do Deezer nao encontrada")
		}
		return []QueueTrack{makeTrack(tr, "", "")}, nil
	}

	var tracks []QueueTrack
	var fallbackArtist, fallbackCover string
	var nextURL string

	if kind == "album" {
		body, err := fetchSourceBytes(fmt.Sprintf("%s/album/%s", base, id))
		if err != nil {
			return nil, fmt.Errorf("falha ao consultar album no Deezer: %w", err)
		}
		var alb struct {
			CoverBig    string   `json:"cover_big"`
			CoverMedium string   `json:"cover_medium"`
			Cover       string   `json:"cover"`
			Artist      dzArtist `json:"artist"`
			Error       *dzError `json:"error"`
			Tracks      struct {
				Data []dzTrack `json:"data"`
				Next string    `json:"next"`
			} `json:"tracks"`
		}
		if err := json.Unmarshal(body, &alb); err != nil {
			return nil, fmt.Errorf("resposta invalida do Deezer: %w", err)
		}
		if alb.Error != nil {
			return nil, fmt.Errorf("Deezer: %s", alb.Error.Message)
		}
		fallbackArtist = alb.Artist.Name
		fallbackCover = pickCover(dzAlbum{CoverBig: alb.CoverBig, CoverMedium: alb.CoverMedium, Cover: alb.Cover})
		for _, t := range alb.Tracks.Data {
			if cleanText(t.Title) == "" {
				continue
			}
			tracks = append(tracks, makeTrack(t, fallbackArtist, fallbackCover))
			if len(tracks) >= maxItems {
				return tracks, nil
			}
		}
		nextURL = alb.Tracks.Next
	} else {
		nextURL = fmt.Sprintf("%s/playlist/%s/tracks?limit=100", base, id)
	}

	pages := 0
	for nextURL != "" && len(tracks) < maxItems && pages < 10 {
		pages++
		body, err := fetchSourceBytes(nextURL)
		if err != nil {
			if len(tracks) > 0 {
				break
			}
			return nil, fmt.Errorf("falha ao consultar lista no Deezer: %w", err)
		}
		var page struct {
			Data  []dzTrack `json:"data"`
			Next  string    `json:"next"`
			Error *dzError  `json:"error"`
		}
		if err := json.Unmarshal(body, &page); err != nil {
			if len(tracks) > 0 {
				break
			}
			return nil, fmt.Errorf("resposta invalida do Deezer: %w", err)
		}
		if page.Error != nil {
			if len(tracks) > 0 {
				break
			}
			return nil, fmt.Errorf("Deezer: %s", page.Error.Message)
		}
		for _, t := range page.Data {
			if cleanText(t.Title) == "" {
				continue
			}
			tracks = append(tracks, makeTrack(t, fallbackArtist, fallbackCover))
			if len(tracks) >= maxItems {
				return tracks, nil
			}
		}
		nextURL = page.Next
	}

	if len(tracks) == 0 {
		return nil, fmt.Errorf("nenhuma faixa encontrada no link do Deezer")
	}
	return tracks, nil
}

func resolveSpotifyURL(rawURL, requestedBy string, maxItems int) ([]QueueTrack, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("link do Spotify invalido")
	}
	m := reSpotifyPath.FindStringSubmatch(u.Path)
	if len(m) < 3 {
		return nil, fmt.Errorf("link do Spotify nao suportado (use track, album ou playlist)")
	}
	kind := strings.ToLower(m[1])
	id := m[2]
	if maxItems < 1 {
		maxItems = 150
	}

	base := strings.TrimRight(spotifyBase, "/")
	embedURL := fmt.Sprintf("%s/embed/%s/%s", base, kind, id)
	if body, fetchErr := fetchSourceBytes(embedURL); fetchErr == nil {
		if tracks := parseSpotifyEmbedHTML(string(body), kind, requestedBy, maxItems); len(tracks) > 0 {
			return tracks, nil
		}
	}

	oembedURL := fmt.Sprintf("%s/oembed?url=%s", base, url.QueryEscape(rawURL))
	body, err := fetchSourceBytes(oembedURL)
	if err != nil {
		return nil, fmt.Errorf("nao foi possivel carregar metadados do Spotify: %w", err)
	}
	var oe struct {
		Title        string `json:"title"`
		AuthorName   string `json:"author_name"`
		ThumbnailURL string `json:"thumbnail_url"`
	}
	if err := json.Unmarshal(body, &oe); err != nil {
		return nil, fmt.Errorf("resposta invalida do Spotify: %w", err)
	}
	title := cleanText(oe.Title)
	if title == "" {
		return nil, fmt.Errorf("nao foi possivel extrair a faixa do Spotify")
	}
	artist := cleanText(oe.AuthorName)
	if artist == "" {
		artist = "Spotify"
	}
	return []QueueTrack{{
		Title:         title,
		Artist:        artist,
		DurationSec:   0,
		DurationLabel: "00:00",
		Thumbnail:     cleanText(oe.ThumbnailURL),
		URL:           "",
		RequestedBy:   requestedBy,
		Source:        sourceSpotify,
		SearchQuery:   buildLazySearchQuery(title, cleanText(oe.AuthorName)),
	}}, nil
}

func extractSpotifyTrackID(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	if strings.HasPrefix(strings.ToLower(trimmed), "spotify:track:") {
		id := strings.TrimSpace(trimmed[len("spotify:track:"):])
		if idx := strings.IndexAny(id, "?&#/:"); idx >= 0 {
			id = id[:idx]
		}
		return id
	}
	if u, err := url.Parse(trimmed); err == nil {
		if m := reSpotifyPath.FindStringSubmatch(u.Path); len(m) >= 3 && strings.EqualFold(m[1], "track") {
			return m[2]
		}
	}
	return ""
}

func fetchSpotifyTrackThumbnail(trackID string) string {
	id := strings.TrimSpace(trackID)
	if id == "" {
		return ""
	}
	spotifyThumbCacheMu.RLock()
	if cached, ok := spotifyThumbCache[id]; ok {
		spotifyThumbCacheMu.RUnlock()
		return cached
	}
	spotifyThumbCacheMu.RUnlock()

	base := strings.TrimRight(spotifyBase, "/")
	trackURL := "https://open.spotify.com/track/" + url.PathEscape(id)
	oembedURL := fmt.Sprintf("%s/oembed?url=%s", base, url.QueryEscape(trackURL))
	body, err := fetchSourceBytes(oembedURL)
	if err != nil {
		return ""
	}
	var oe struct {
		ThumbnailURL string `json:"thumbnail_url"`
	}
	if err := json.Unmarshal(body, &oe); err != nil {
		return ""
	}
	thumb := cleanText(oe.ThumbnailURL)
	if thumb != "" {
		spotifyThumbCacheMu.Lock()
		if len(spotifyThumbCache) > 2000 {
			spotifyThumbCache = make(map[string]string)
		}
		spotifyThumbCache[id] = thumb
		spotifyThumbCacheMu.Unlock()
	}
	return thumb
}

func parseSpotifyEmbedHTML(html, kind, requestedBy string, maxItems int) []QueueTrack {
	sm := reNextDataScript.FindStringSubmatch(html)
	if len(sm) < 2 {
		return nil
	}
	type spImage struct {
		URL    string `json:"url"`
		Width  int    `json:"width"`
		Height int    `json:"height"`
	}
	type spArtist struct {
		Name string `json:"name"`
	}
	type spTrackItem struct {
		URI      string `json:"uri"`
		Title    string `json:"title"`
		Subtitle string `json:"subtitle"`
		Duration int    `json:"duration"`
	}
	var payload struct {
		Props struct {
			PageProps struct {
				State struct {
					Data struct {
						Entity struct {
							Type           string        `json:"type"`
							Name           string        `json:"name"`
							Title          string        `json:"title"`
							Duration       int           `json:"duration"`
							Artists        []spArtist    `json:"artists"`
							TrackList      []spTrackItem `json:"trackList"`
							VisualIdentity struct {
								Image []spImage `json:"image"`
							} `json:"visualIdentity"`
							CoverArt struct {
								Sources []spImage `json:"sources"`
							} `json:"coverArt"`
						} `json:"entity"`
					} `json:"data"`
				} `json:"state"`
			} `json:"pageProps"`
		} `json:"props"`
	}
	if err := json.Unmarshal([]byte(sm[1]), &payload); err != nil {
		return nil
	}

	ent := payload.Props.PageProps.State.Data.Entity
	pickImg := func(imgs []spImage) string {
		best := ""
		bestW := -1
		for _, img := range imgs {
			if strings.TrimSpace(img.URL) == "" {
				continue
			}
			if img.Width >= bestW {
				best = strings.TrimSpace(img.URL)
				bestW = img.Width
			}
		}
		return best
	}
	cover := pickImg(ent.VisualIdentity.Image)
	if cover == "" {
		cover = pickImg(ent.CoverArt.Sources)
	}

	var artistNames []string
	for _, a := range ent.Artists {
		if n := cleanText(a.Name); n != "" {
			artistNames = append(artistNames, n)
		}
	}
	entityArtist := strings.Join(artistNames, ", ")

	if kind == "track" || ent.Type == "track" {
		title := cleanText(ent.Name)
		if title == "" {
			title = cleanText(ent.Title)
		}
		if title == "" {
			return nil
		}
		durSec := ent.Duration / 1000
		displayArtist := entityArtist
		if displayArtist == "" {
			displayArtist = "Spotify"
		}
		return []QueueTrack{{
			Title:         title,
			Artist:        displayArtist,
			DurationSec:   durSec,
			DurationLabel: formatDuration(durSec),
			Thumbnail:     cover,
			URL:           "",
			RequestedBy:   requestedBy,
			Source:        sourceSpotify,
			SearchQuery:   buildLazySearchQuery(title, entityArtist),
		}}
	}

	isPlaylist := kind == "playlist" || ent.Type == "playlist"
	tracks := make([]QueueTrack, 0, len(ent.TrackList))
	for _, item := range ent.TrackList {
		title := cleanText(item.Title)
		if title == "" {
			continue
		}
		artist := cleanText(item.Subtitle)
		if artist == "" {
			artist = entityArtist
		}
		displayArtist := artist
		if displayArtist == "" {
			displayArtist = "Spotify"
		}
		durSec := item.Duration / 1000
		tracks = append(tracks, QueueTrack{
			Title:         title,
			Artist:        displayArtist,
			DurationSec:   durSec,
			DurationLabel: formatDuration(durSec),
			Thumbnail:     cover,
			URL:           "",
			RequestedBy:   requestedBy,
			Source:        sourceSpotify,
			SearchQuery:   buildLazySearchQuery(title, artist),
			SourceTrackID: extractSpotifyTrackID(item.URI),
			CoverFallback: isPlaylist && cover != "",
		})
		if len(tracks) >= maxItems {
			break
		}
	}
	return tracks
}

func parseISO8601Duration(raw string) int {
	m := reISO8601Duration.FindStringSubmatch(strings.TrimSpace(raw))
	if len(m) < 4 {
		return 0
	}
	var total float64
	if m[1] != "" {
		if h, err := strconv.Atoi(m[1]); err == nil {
			total += float64(h * 3600)
		}
	}
	if m[2] != "" {
		if minVal, err := strconv.Atoi(m[2]); err == nil {
			total += float64(minVal * 60)
		}
	}
	if m[3] != "" {
		if sec, err := strconv.ParseFloat(m[3], 64); err == nil {
			total += sec
		}
	}
	return int(total)
}

func upgradeAppleArtworkURL(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" {
		return ""
	}
	trimmed = strings.ReplaceAll(trimmed, "{w}x{h}", "600x600")
	trimmed = strings.ReplaceAll(trimmed, "{f}", "jpg")
	return reItunesThumbSize.ReplaceAllString(trimmed, "600x600bb")
}

func resolveAppleMusicURL(rawURL, requestedBy string, maxItems int) ([]QueueTrack, error) {
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("link do Apple Music invalido")
	}
	if maxItems < 1 {
		maxItems = 150
	}

	country := ""
	if cm := reAppleCountry.FindStringSubmatch(u.Path); len(cm) >= 2 {
		country = strings.ToLower(cm[1])
	}

	songID := strings.TrimSpace(u.Query().Get("i"))
	if songID == "" {
		if sm := reAppleSongPath.FindStringSubmatch(u.Path); len(sm) >= 2 {
			songID = sm[1]
		}
	}
	if songID != "" {
		return resolveItunesLookup(songID, country, requestedBy, 1)
	}

	if am := reAppleAlbumPath.FindStringSubmatch(u.Path); len(am) >= 2 {
		return resolveItunesLookup(am[1], country, requestedBy, maxItems)
	}

	if reApplePlaylistID.MatchString(u.Path) {
		body, err := fetchSourceBytes(rawURL)
		if err != nil {
			return nil, fmt.Errorf("falha ao carregar playlist do Apple Music: %w", err)
		}
		tracks := parseAppleMusicPlaylistHTML(string(body), requestedBy, maxItems)
		if len(tracks) == 0 {
			return nil, fmt.Errorf("nao foi possivel extrair faixas desta playlist do Apple Music")
		}
		return tracks, nil
	}

	return nil, fmt.Errorf("link do Apple Music nao suportado (use musica, album ou playlist)")
}

func resolveItunesLookup(id, country, requestedBy string, maxItems int) ([]QueueTrack, error) {
	q := url.Values{}
	q.Set("id", id)
	q.Set("entity", "song")
	if maxItems > 1 {
		q.Set("limit", strconv.Itoa(maxItems))
	}
	if country != "" {
		q.Set("country", country)
	}
	base := strings.TrimRight(itunesLookupBase, "/")
	body, err := fetchSourceBytes(base + "/lookup?" + q.Encode())
	if err != nil {
		return nil, fmt.Errorf("falha ao consultar iTunes API: %w", err)
	}
	var parsed struct {
		Results []struct {
			WrapperType     string `json:"wrapperType"`
			Kind            string `json:"kind"`
			TrackName       string `json:"trackName"`
			ArtistName      string `json:"artistName"`
			TrackTimeMillis int    `json:"trackTimeMillis"`
			ArtworkURL100   string `json:"artworkUrl100"`
			ArtworkURL60    string `json:"artworkUrl60"`
		} `json:"results"`
	}
	if err := json.Unmarshal(body, &parsed); err != nil {
		return nil, fmt.Errorf("resposta invalida do Apple Music: %w", err)
	}
	var tracks []QueueTrack
	for _, r := range parsed.Results {
		if r.WrapperType != "track" || (r.Kind != "" && r.Kind != "song") {
			continue
		}
		title := cleanText(r.TrackName)
		if title == "" {
			continue
		}
		artist := cleanText(r.ArtistName)
		displayArtist := artist
		if displayArtist == "" {
			displayArtist = "Apple Music"
		}
		durSec := r.TrackTimeMillis / 1000
		thumb := upgradeAppleArtworkURL(r.ArtworkURL100)
		if thumb == "" {
			thumb = upgradeAppleArtworkURL(r.ArtworkURL60)
		}
		tracks = append(tracks, QueueTrack{
			Title:         title,
			Artist:        displayArtist,
			DurationSec:   durSec,
			DurationLabel: formatDuration(durSec),
			Thumbnail:     thumb,
			URL:           "",
			RequestedBy:   requestedBy,
			Source:        sourceAppleMusic,
			SearchQuery:   buildLazySearchQuery(title, artist),
		})
		if len(tracks) >= maxItems {
			break
		}
	}
	if len(tracks) == 0 {
		return nil, fmt.Errorf("nenhuma faixa encontrada no link do Apple Music")
	}
	return tracks, nil
}

func extractAppleArtist(raw interface{}) string {
	switch v := raw.(type) {
	case string:
		return cleanText(v)
	case map[string]interface{}:
		if n, ok := v["name"].(string); ok {
			return cleanText(n)
		}
	case []interface{}:
		var names []string
		for _, el := range v {
			if n := extractAppleArtist(el); n != "" {
				names = append(names, n)
			}
		}
		return strings.Join(names, ", ")
	}
	return ""
}

func parseAppleMusicPlaylistHTML(html, requestedBy string, maxItems int) []QueueTrack {
	// Strategy 1: JSON-LD MusicPlaylist
	for _, m := range reLDJSONScript.FindAllStringSubmatch(html, -1) {
		if len(m) < 2 {
			continue
		}
		var doc map[string]interface{}
		if err := json.Unmarshal([]byte(strings.TrimSpace(m[1])), &doc); err != nil {
			continue
		}
		t, _ := doc["@type"].(string)
		if !strings.EqualFold(t, "MusicPlaylist") {
			continue
		}
		cover := ""
		if img, ok := doc["image"].(string); ok {
			cover = upgradeAppleArtworkURL(img)
		}
		rawTracks, ok := doc["track"].([]interface{})
		if !ok {
			continue
		}
		var tracks []QueueTrack
		for _, rt := range rawTracks {
			tm, ok := rt.(map[string]interface{})
			if !ok {
				continue
			}
			title, _ := tm["name"].(string)
			title = cleanText(title)
			if title == "" {
				continue
			}
			artist := extractAppleArtist(tm["byArtist"])
			displayArtist := artist
			if displayArtist == "" {
				displayArtist = "Apple Music"
			}
			durSec := 0
			if ds, ok := tm["duration"].(string); ok {
				durSec = parseISO8601Duration(ds)
			}
			thumb := cover
			coverIsFallback := cover != ""
			if img, ok := tm["image"].(string); ok && strings.TrimSpace(img) != "" {
				thumb = upgradeAppleArtworkURL(img)
				coverIsFallback = false
			}
			tracks = append(tracks, QueueTrack{
				Title:         title,
				Artist:        displayArtist,
				DurationSec:   durSec,
				DurationLabel: formatDuration(durSec),
				Thumbnail:     thumb,
				URL:           "",
				RequestedBy:   requestedBy,
				Source:        sourceAppleMusic,
				SearchQuery:   buildLazySearchQuery(title, artist),
				CoverFallback: coverIsFallback,
			})
			if len(tracks) >= maxItems {
				return tracks
			}
		}
		if len(tracks) > 0 {
			return tracks
		}
	}

	// Strategy 2: serialized-server-data fallback
	if sm := reSerializedData.FindStringSubmatch(html); len(sm) >= 2 {
		var root interface{}
		if err := json.Unmarshal([]byte(strings.TrimSpace(sm[1])), &root); err == nil {
			var tracks []QueueTrack
			seen := make(map[string]bool)
			var walk func(node interface{})
			walk = func(node interface{}) {
				if len(tracks) >= maxItems {
					return
				}
				switch v := node.(type) {
				case map[string]interface{}:
					if attrs, ok := v["attributes"].(map[string]interface{}); ok {
						name, _ := attrs["name"].(string)
						artistName, _ := attrs["artistName"].(string)
						durMs, hasDur := attrs["durationInMillis"].(float64)
						if cleanText(name) != "" && cleanText(artistName) != "" && hasDur && durMs > 0 {
							key := strings.ToLower(cleanText(artistName) + "|" + cleanText(name))
							if !seen[key] {
								seen[key] = true
								thumb := ""
								if art, ok := attrs["artwork"].(map[string]interface{}); ok {
									if u, ok := art["url"].(string); ok {
										thumb = upgradeAppleArtworkURL(u)
									}
								}
								durSec := int(durMs / 1000)
								tracks = append(tracks, QueueTrack{
									Title:         cleanText(name),
									Artist:        cleanText(artistName),
									DurationSec:   durSec,
									DurationLabel: formatDuration(durSec),
									Thumbnail:     thumb,
									URL:           "",
									RequestedBy:   requestedBy,
									Source:        sourceAppleMusic,
									SearchQuery:   buildLazySearchQuery(name, artistName),
								})
								if len(tracks) >= maxItems {
									return
								}
							}
						}
					}
					for _, child := range v {
						walk(child)
					}
				case []interface{}:
					for _, child := range v {
						walk(child)
					}
				}
			}
			walk(root)
			if len(tracks) > 0 {
				return tracks
			}
		}
	}

	return nil
}

func pickBestYouTubeCandidate(track QueueTrack, candidates []ytSearchCandidate) (ytSearchCandidate, bool) {
	if len(candidates) == 0 {
		return ytSearchCandidate{}, false
	}
	origTitleLower := strings.ToLower(cleanText(track.Title))
	origArtistLower := strings.ToLower(cleanText(track.Artist))
	artistTokens := strings.Fields(strings.NewReplacer(",", " ", "&", " ", "-", " ", "feat.", " ", "ft.", " ").Replace(origArtistLower))

	bestIdx := -1
	bestScore := -1 << 30

	for i, c := range candidates {
		if strings.TrimSpace(c.URL) == "" || strings.TrimSpace(c.Title) == "" {
			continue
		}
		score := 0
		candTitleLower := strings.ToLower(c.Title)
		candChanLower := strings.ToLower(strings.TrimSpace(c.Channel + " " + c.Uploader))

		// Duration proximity scoring
		if track.DurationSec > 0 && c.DurationSec > 0 {
			diff := track.DurationSec - c.DurationSec
			if diff < 0 {
				diff = -diff
			}
			switch {
			case diff <= 3:
				score += 50
			case diff <= 7:
				score += 35
			case diff <= 15:
				score += 15
			case diff <= 30:
				score += 0
			case diff <= 90:
				score -= 35
			default:
				score -= 80
			}
		}

		// Penalize unwanted edits/covers/live versions unless present in original title
		for _, nm := range negativeTitleMarkers {
			if strings.Contains(candTitleLower, nm.term) && !strings.Contains(origTitleLower, nm.term) {
				score -= nm.penalty
			}
		}

		// Reward official audio/topic channels
		if strings.Contains(candChanLower, "- topic") {
			score += 25
		}
		if strings.Contains(candChanLower, "vevo") {
			score += 20
		}
		if strings.Contains(candTitleLower, "official audio") || strings.Contains(candTitleLower, "audio oficial") {
			score += 20
		} else if strings.Contains(candTitleLower, "official video") || strings.Contains(candTitleLower, "clipe oficial") {
			score += 10
		}

		// Title match
		if origTitleLower != "" && strings.Contains(candTitleLower, origTitleLower) {
			score += 25
		}

		// Artist match
		if len(artistTokens) > 0 {
			matched := false
			for _, tok := range artistTokens {
				if len(tok) < 2 {
					continue
				}
				if strings.Contains(candChanLower, tok) || strings.Contains(candTitleLower, tok) {
					matched = true
					break
				}
			}
			if matched {
				score += 20
			}
		}

		if score > bestScore {
			bestScore = score
			bestIdx = i
		}
	}

	if bestIdx < 0 {
		return ytSearchCandidate{}, false
	}
	return candidates[bestIdx], true
}

func resolveTrackViaMultiSource(rawQuery, requestedBy string, maxItems int) (tracks []QueueTrack, handled bool, effectiveSource string, expandedURL string, err error) {
	trimmed := strings.TrimSpace(rawQuery)
	if !isHTTPURL(trimmed) {
		return nil, false, sourceYouTube, trimmed, nil
	}
	expanded := expandShortMusicURL(trimmed)
	src := detectMusicSource(expanded)
	switch src {
	case sourceDeezer:
		ts, rErr := resolveDeezerURL(expanded, requestedBy, maxItems)
		return ts, true, sourceDeezer, expanded, rErr
	case sourceSpotify:
		ts, rErr := resolveSpotifyURL(expanded, requestedBy, maxItems)
		return ts, true, sourceSpotify, expanded, rErr
	case sourceAppleMusic:
		ts, rErr := resolveAppleMusicURL(expanded, requestedBy, maxItems)
		return ts, true, sourceAppleMusic, expanded, rErr
	case sourceDirect:
		_, icy := probeDirectAudioContentType(expanded)
		return []QueueTrack{buildDirectStreamTrack(expanded, requestedBy, icy)}, true, sourceDirect, expanded, nil
	case "":
		if isAudio, icy := probeDirectAudioContentType(expanded); isAudio {
			return []QueueTrack{buildDirectStreamTrack(expanded, requestedBy, icy)}, true, sourceDirect, expanded, nil
		}
		return nil, false, "", expanded, nil
	default:
		return nil, false, src, expanded, nil
	}
}
