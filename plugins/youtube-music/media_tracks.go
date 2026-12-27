package main

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"

	"golang.org/x/image/font/gofont/gobold"
	"golang.org/x/image/font/gofont/goregular"
)

const maxSubtitleBody = 4 << 20 // 4 MiB

type MediaTrackOption struct {
	ID    string `json:"id"`
	Label string `json:"label"`
	Lang  string `json:"lang,omitempty"`
	Auto  bool   `json:"auto,omitempty"`
}

type youtubeSubtitleEntry struct {
	Option MediaTrackOption
	URL    string
	Ext    string
}

type youtubeMediaTrackCatalog struct {
	AudioTracks []MediaTrackOption
	Subtitles   []youtubeSubtitleEntry
	ExpiresAt   time.Time
}

var (
	reSafeLangCode = regexp.MustCompile(`^[a-zA-Z0-9_-]{1,24}$`)
	reVTTTags      = regexp.MustCompile(`<[^>]+>`)
	reTimestamp    = regexp.MustCompile(`^(?:(\d{1,2}):)?(\d{2}):(\d{2})[.,](\d{3})$`)

	ffmpegSubFilterMu    sync.Mutex
	ffmpegSubFilterCache = make(map[string]bool)

	languageDisplayNames = map[string]string{
		"pt":      "Português",
		"pt-br":   "Português (BR)",
		"pt-pt":   "Português (PT)",
		"en":      "English",
		"en-us":   "English (US)",
		"en-gb":   "English (UK)",
		"es":      "Español",
		"es-419":  "Español (LatAm)",
		"es-es":   "Español (ES)",
		"fr":      "Français",
		"de":      "Deutsch",
		"it":      "Italiano",
		"ja":      "日本語",
		"ko":      "한국어",
		"ru":      "Русский",
		"zh-hans": "中文 (简体)",
		"zh-hant": "中文 (繁體)",
	}

	preferredLangPriority = map[string]int{
		"pt-br":   1,
		"pt":      2,
		"pt-pt":   3,
		"en":      4,
		"en-us":   5,
		"en-gb":   6,
		"es":      7,
		"es-419":  8,
		"es-es":   9,
		"fr":      10,
		"de":      11,
		"it":      12,
		"ja":      13,
		"ko":      14,
		"ru":      15,
		"zh-hans": 16,
		"zh-hant": 17,
	}

	allowedAutoCaptionLangs = map[string]bool{
		"pt":      true,
		"pt-br":   true,
		"en":      true,
		"es":      true,
		"fr":      true,
		"de":      true,
		"it":      true,
		"ja":      true,
		"ko":      true,
		"ru":      true,
		"zh-hans": true,
		"zh-hant": true,
	}
)

func sanitizeAudioLang(raw string) string {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || strings.EqualFold(trimmed, "default") || strings.EqualFold(trimmed, "padrao") || strings.EqualFold(trimmed, "padrão") {
		return ""
	}
	if !reSafeLangCode.MatchString(trimmed) {
		return ""
	}
	return trimmed
}

func formatLanguageLabel(code string) string {
	lower := strings.ToLower(strings.TrimSpace(code))
	if name, ok := languageDisplayNames[lower]; ok {
		return name
	}
	if idx := strings.Index(lower, "-"); idx > 0 {
		if baseName, ok := languageDisplayNames[lower[:idx]]; ok {
			return fmt.Sprintf("%s (%s)", baseName, strings.ToUpper(code[idx+1:]))
		}
	}
	return strings.ToUpper(code)
}

func langPriority(code string) int {
	lower := strings.ToLower(strings.TrimSpace(code))
	if p, ok := preferredLangPriority[lower]; ok {
		return p
	}
	if idx := strings.Index(lower, "-"); idx > 0 {
		if p, ok := preferredLangPriority[lower[:idx]]; ok {
			return p + 20
		}
	}
	return 100
}

func buildYTDLPAudioFormatSelector(audioLang string) string {
	clean := sanitizeAudioLang(audioLang)
	if clean == "" {
		return "bestaudio[ext=webm]/bestaudio/best"
	}
	return fmt.Sprintf(
		"bestaudio[language=%s]/bestaudio[language^=%s]/bestaudio[ext=webm]/bestaudio/best",
		clean,
		clean,
	)
}

func buildYTDLPVideoFormatSelectorWithAudio(maxHeight int, audioLang string) string {
	clean := sanitizeAudioLang(audioLang)
	if clean == "" {
		return buildYTDLPVideoFormatSelector(maxHeight)
	}
	if maxHeight <= 0 {
		maxHeight = 720
	}
	return fmt.Sprintf(
		"bestvideo[height<=%d][fps<=30][vcodec^=avc1]+bestaudio[language=%s]/bestvideo[height<=%d][fps<=30][vcodec^=avc1]+bestaudio[language^=%s]/bestvideo[height<=%d][fps<=30]+bestaudio[language=%s]/bestvideo[height<=%d][fps<=30]+bestaudio[language^=%s]/bestvideo[height<=%d][fps<=30][vcodec^=avc1]+bestaudio[ext=webm]/bestvideo[height<=%d][fps<=30]+bestaudio/best[height<=%d]/best",
		maxHeight, clean,
		maxHeight, clean,
		maxHeight, clean,
		maxHeight, clean,
		maxHeight,
		maxHeight,
		maxHeight,
	)
}

func parseYouTubeMediaTracks(rawJSON []byte) ([]MediaTrackOption, []youtubeSubtitleEntry, error) {
	type rawFormat struct {
		VCodec     string  `json:"vcodec"`
		ACodec     string  `json:"acodec"`
		Language   string  `json:"language"`
		FormatNote string  `json:"format_note"`
		LangPref   float64 `json:"language_preference"`
	}
	type rawSubTrack struct {
		Ext string `json:"ext"`
		URL string `json:"url"`
	}
	var dump struct {
		Formats           []rawFormat              `json:"formats"`
		Subtitles         map[string][]rawSubTrack `json:"subtitles"`
		AutomaticCaptions map[string][]rawSubTrack `json:"automatic_captions"`
	}
	if err := json.Unmarshal(rawJSON, &dump); err != nil {
		return nil, nil, err
	}

	type audioMeta struct {
		code       string
		isOriginal bool
		isDub      bool
		langPref   float64
	}
	audioByLang := make(map[string]*audioMeta)
	for _, f := range dump.Formats {
		ac := strings.ToLower(strings.TrimSpace(f.ACodec))
		vc := strings.ToLower(strings.TrimSpace(f.VCodec))
		if ac == "" || ac == "none" || (vc != "" && vc != "none") {
			continue
		}
		lang := strings.TrimSpace(f.Language)
		if lang == "" {
			continue
		}
		key := strings.ToLower(lang)
		noteLower := strings.ToLower(f.FormatNote)
		isOrig := strings.Contains(noteLower, "original") || f.LangPref > 0
		isDub := strings.Contains(noteLower, "dub") || strings.Contains(noteLower, "descriptive")
		if existing, ok := audioByLang[key]; ok {
			if isOrig {
				existing.isOriginal = true
			}
			if f.LangPref > existing.langPref {
				existing.langPref = f.LangPref
			}
			if isDub && !existing.isOriginal {
				existing.isDub = true
			}
		} else {
			audioByLang[key] = &audioMeta{
				code:       lang,
				isOriginal: isOrig,
				isDub:      isDub && !isOrig,
				langPref:   f.LangPref,
			}
		}
	}

	audioList := make([]*audioMeta, 0, len(audioByLang))
	for _, m := range audioByLang {
		audioList = append(audioList, m)
	}
	sort.Slice(audioList, func(i, j int) bool {
		if audioList[i].isOriginal != audioList[j].isOriginal {
			return audioList[i].isOriginal
		}
		pi, pj := langPriority(audioList[i].code), langPriority(audioList[j].code)
		if pi != pj {
			return pi < pj
		}
		return strings.ToLower(audioList[i].code) < strings.ToLower(audioList[j].code)
	})

	audioTracks := make([]MediaTrackOption, 0, len(audioList))
	for _, m := range audioList {
		label := formatLanguageLabel(m.code)
		if m.isOriginal {
			label += " (Original)"
		} else if m.isDub {
			label += " (Dub)"
		}
		audioTracks = append(audioTracks, MediaTrackOption{
			ID:    m.code,
			Label: label,
			Lang:  m.code,
		})
	}

	pickSub := func(tracks []rawSubTrack) (string, string) {
		var srtURL string
		for _, t := range tracks {
			ext := strings.ToLower(strings.TrimSpace(t.Ext))
			u := strings.TrimSpace(t.URL)
			if u == "" {
				continue
			}
			if ext == "vtt" {
				return u, "vtt"
			}
			if ext == "srt" && srtURL == "" {
				srtURL = u
			}
		}
		if srtURL != "" {
			return srtURL, "srt"
		}
		return "", ""
	}

	var manualSubs []youtubeSubtitleEntry
	for code, list := range dump.Subtitles {
		trimmed := strings.TrimSpace(code)
		if trimmed == "" || strings.EqualFold(trimmed, "live_chat") {
			continue
		}
		u, ext := pickSub(list)
		if u == "" {
			continue
		}
		manualSubs = append(manualSubs, youtubeSubtitleEntry{
			Option: MediaTrackOption{
				ID:    "manual:" + trimmed,
				Label: formatLanguageLabel(trimmed),
				Lang:  trimmed,
				Auto:  false,
			},
			URL: u,
			Ext: ext,
		})
	}
	sort.Slice(manualSubs, func(i, j int) bool {
		pi, pj := langPriority(manualSubs[i].Option.Lang), langPriority(manualSubs[j].Option.Lang)
		if pi != pj {
			return pi < pj
		}
		return strings.ToLower(manualSubs[i].Option.Lang) < strings.ToLower(manualSubs[j].Option.Lang)
	})

	var autoSubs []youtubeSubtitleEntry
	for code, list := range dump.AutomaticCaptions {
		trimmed := strings.TrimSpace(code)
		if !allowedAutoCaptionLangs[strings.ToLower(trimmed)] {
			continue
		}
		u, ext := pickSub(list)
		if u == "" {
			continue
		}
		autoSubs = append(autoSubs, youtubeSubtitleEntry{
			Option: MediaTrackOption{
				ID:    "auto:" + trimmed,
				Label: formatLanguageLabel(trimmed) + " (Auto)",
				Lang:  trimmed,
				Auto:  true,
			},
			URL: u,
			Ext: ext,
		})
	}
	sort.Slice(autoSubs, func(i, j int) bool {
		pi, pj := langPriority(autoSubs[i].Option.Lang), langPriority(autoSubs[j].Option.Lang)
		if pi != pj {
			return pi < pj
		}
		return strings.ToLower(autoSubs[i].Option.Lang) < strings.ToLower(autoSubs[j].Option.Lang)
	})

	subtitles := make([]youtubeSubtitleEntry, 0, len(manualSubs)+len(autoSubs))
	subtitles = append(subtitles, manualSubs...)
	subtitles = append(subtitles, autoSubs...)

	return audioTracks, subtitles, nil
}

func parseSubTimestampMs(s string) (int64, bool) {
	m := reTimestamp.FindStringSubmatch(strings.TrimSpace(s))
	if len(m) < 5 {
		return 0, false
	}
	var h, minVal, sec, ms int64
	if m[1] != "" {
		h, _ = strconv.ParseInt(m[1], 10, 64)
	}
	minVal, _ = strconv.ParseInt(m[2], 10, 64)
	sec, _ = strconv.ParseInt(m[3], 10, 64)
	ms, _ = strconv.ParseInt(m[4], 10, 64)
	return ((h*3600 + minVal*60 + sec) * 1000) + ms, true
}

func formatSRTTimestampMs(ms int64) string {
	if ms < 0 {
		ms = 0
	}
	h := ms / 3600000
	ms %= 3600000
	m := ms / 60000
	ms %= 60000
	s := ms / 1000
	rem := ms % 1000
	return fmt.Sprintf("%02d:%02d:%02d,%03d", h, m, s, rem)
}

func cleanCueLine(line string) string {
	s := reVTTTags.ReplaceAllString(line, "")
	s = strings.NewReplacer(
		"&amp;", "&",
		"&nbsp;", " ",
		"&lt;", "<",
		"&gt;", ">",
		"&#39;", "'",
		"&quot;", `"`,
	).Replace(s)
	return strings.TrimSpace(s)
}

func ensureEmbeddedSubtitleFontsDir(dataDir string) (string, error) {
	base := strings.TrimSpace(dataDir)
	if base == "" {
		base = os.TempDir()
	}
	dir := filepath.Join(base, "fonts")
	if err := os.MkdirAll(dir, 0755); err != nil {
		return "", err
	}
	fonts := []struct {
		name string
		data []byte
	}{
		{"Go-Regular.ttf", goregular.TTF},
		{"Go-Bold.ttf", gobold.TTF},
	}
	for _, f := range fonts {
		target := filepath.Join(dir, f.name)
		if info, err := os.Stat(target); err == nil && !info.IsDir() && info.Size() == int64(len(f.data)) {
			continue
		}
		if err := os.WriteFile(target, f.data, 0644); err != nil {
			return "", err
		}
	}
	return dir, nil
}

func convertAndShiftVTTToSRT(raw []byte, startSec int) ([]byte, bool) {
	data, count := convertAndShiftVTTToSRTWithCount(raw, startSec)
	return data, count > 0
}

func convertAndShiftVTTToSRTWithCount(raw []byte, startSec int) ([]byte, int) {
	if len(raw) == 0 {
		return nil, 0
	}
	// Strip UTF-8 BOM
	if len(raw) >= 3 && raw[0] == 0xEF && raw[1] == 0xBB && raw[2] == 0xBF {
		raw = raw[3:]
	}
	text := strings.ReplaceAll(string(raw), "\r\n", "\n")
	text = strings.ReplaceAll(text, "\r", "\n")
	blocks := strings.Split(text, "\n\n")

	shiftMs := int64(0)
	if startSec > 0 {
		shiftMs = int64(startSec) * 1000
	}

	var out bytes.Buffer
	cueIdx := 0
	var prevEmittedLine string

	for _, blk := range blocks {
		lines := strings.Split(blk, "\n")
		arrowIdx := -1
		for i, ln := range lines {
			if strings.Contains(ln, "-->") {
				arrowIdx = i
				break
			}
		}
		if arrowIdx < 0 {
			continue
		}
		parts := strings.SplitN(lines[arrowIdx], "-->", 2)
		if len(parts) != 2 {
			continue
		}
		startMs, ok1 := parseSubTimestampMs(parts[0])
		endField := strings.Fields(parts[1])
		if len(endField) == 0 {
			continue
		}
		endMs, ok2 := parseSubTimestampMs(endField[0])
		if !ok1 || !ok2 {
			continue
		}

		startMs -= shiftMs
		endMs -= shiftMs
		if endMs <= 0 {
			continue
		}
		if startMs < 0 {
			startMs = 0
		}
		if endMs <= startMs {
			endMs = startMs + 500
		}

		var cleaned []string
		for _, ln := range lines[arrowIdx+1:] {
			c := cleanCueLine(ln)
			if c == "" {
				continue
			}
			// Deduplicate consecutive identical lines within the same cue
			if len(cleaned) > 0 && cleaned[len(cleaned)-1] == c {
				continue
			}
			cleaned = append(cleaned, c)
		}
		if len(cleaned) == 0 {
			continue
		}
		// Deduplicate YouTube rolling auto-caption overlap with previous cue's last line
		if len(cleaned) > 1 && prevEmittedLine != "" && cleaned[0] == prevEmittedLine {
			cleaned = cleaned[1:]
		}
		prevEmittedLine = cleaned[len(cleaned)-1]

		cueIdx++
		fmt.Fprintf(&out, "%d\n%s --> %s\n%s\n\n", cueIdx, formatSRTTimestampMs(startMs), formatSRTTimestampMs(endMs), strings.Join(cleaned, "\n"))
	}

	if cueIdx == 0 {
		return nil, 0
	}
	return out.Bytes(), cueIdx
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

func ffmpegSupportsSubtitlesFilter(ffmpegPath string) bool {
	clean := strings.TrimSpace(ffmpegPath)
	if clean == "" {
		return false
	}
	ffmpegSubFilterMu.Lock()
	if cached, ok := ffmpegSubFilterCache[clean]; ok {
		ffmpegSubFilterMu.Unlock()
		return cached
	}
	ffmpegSubFilterMu.Unlock()

	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	out, err := exec.CommandContext(ctx, clean, "-hide_banner", "-filters").Output()
	supported := err == nil && strings.Contains(string(out), " subtitles ")

	ffmpegSubFilterMu.Lock()
	ffmpegSubFilterCache[clean] = supported
	ffmpegSubFilterMu.Unlock()
	return supported
}

func downloadSubtitleToTempSRT(ctx context.Context, subURL string, startSec int) (string, int, func(), error) {
	noop := func() {}
	reqCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()

	req, err := http.NewRequestWithContext(reqCtx, http.MethodGet, subURL, nil)
	if err != nil {
		return "", 0, noop, err
	}
	req.Header.Set("User-Agent", sourceUserAgent)

	resp, err := sourceHTTPClient.Do(req)
	if err != nil {
		return "", 0, noop, err
	}
	defer resp.Body.Close()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", 0, noop, fmt.Errorf("HTTP %d ao baixar legenda", resp.StatusCode)
	}
	raw, err := io.ReadAll(io.LimitReader(resp.Body, maxSubtitleBody))
	if err != nil {
		return "", 0, noop, err
	}

	converted, cueCount := convertAndShiftVTTToSRTWithCount(raw, startSec)
	if cueCount == 0 {
		return "", 0, noop, fmt.Errorf("legenda vazia ou sem eventos apos %ds", startSec)
	}

	tmpFile, err := os.CreateTemp("", "bm-sub-*.srt")
	if err != nil {
		return "", 0, noop, err
	}
	tmpPath := tmpFile.Name()
	if _, err := tmpFile.Write(converted); err != nil {
		_ = tmpFile.Close()
		_ = os.Remove(tmpPath)
		return "", 0, noop, err
	}
	if err := tmpFile.Close(); err != nil {
		_ = os.Remove(tmpPath)
		return "", 0, noop, err
	}

	return tmpPath, cueCount, func() { _ = os.Remove(tmpPath) }, nil
}
