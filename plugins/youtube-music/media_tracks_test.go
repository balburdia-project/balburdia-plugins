package main

import (
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
)

func TestParseYouTubeMediaTracks(t *testing.T) {
	raw := []byte(`{
		"formats": [
			{"vcodec": "avc1.4d401f", "acodec": "none", "language": "en"},
			{"vcodec": "none", "acodec": "opus", "language": "en", "format_note": "English original (default)", "language_preference": 10},
			{"vcodec": "none", "acodec": "mp4a.40.2", "language": "en", "format_note": "English"},
			{"vcodec": "none", "acodec": "opus", "language": "pt-BR", "format_note": "Portuguese (BR) dubbed"},
			{"vcodec": "none", "acodec": "opus", "language": "es", "format_note": "Spanish"}
		],
		"subtitles": {
			"en": [{"ext": "json3", "url": "https://sub/en.json3"}, {"ext": "vtt", "url": "https://sub/en.vtt"}],
			"pt-BR": [{"ext": "srt", "url": "https://sub/pt.srt"}],
			"live_chat": [{"ext": "json", "url": "https://sub/chat"}]
		},
		"automatic_captions": {
			"pt": [{"ext": "vtt", "url": "https://sub/auto-pt.vtt"}],
			"xx-ignored": [{"ext": "vtt", "url": "https://sub/ignored.vtt"}]
		}
	}`)

	audio, subs, err := parseYouTubeMediaTracks(raw)
	if err != nil {
		t.Fatalf("parseYouTubeMediaTracks error: %v", err)
	}
	if len(audio) != 3 {
		t.Fatalf("expected 3 unique audio tracks, got %d: %+v", len(audio), audio)
	}
	if audio[0].Lang != "en" || !strings.Contains(audio[0].Label, "(Original)") {
		t.Fatalf("expected original English first, got %+v", audio[0])
	}
	if audio[1].Lang != "pt-BR" || !strings.Contains(audio[1].Label, "(Dub)") {
		t.Fatalf("expected dubbed pt-BR second, got %+v", audio[1])
	}

	if len(subs) != 3 {
		t.Fatalf("expected 3 subtitles (2 manual + 1 auto), got %d: %+v", len(subs), subs)
	}
	if subs[0].Option.ID != "manual:pt-BR" || subs[0].Ext != "srt" {
		t.Fatalf("expected manual pt-BR first, got %+v", subs[0])
	}
	if subs[1].Option.ID != "manual:en" || subs[1].Ext != "vtt" {
		t.Fatalf("expected manual en vtt second, got %+v", subs[1])
	}
	if subs[2].Option.ID != "auto:pt" || !subs[2].Option.Auto {
		t.Fatalf("expected auto pt third, got %+v", subs[2])
	}
}

func TestConvertAndShiftVTTToSRT(t *testing.T) {
	vtt := "\xef\xbb\xbfWEBVTT\n\n" +
		"00:00:02.000 --> 00:00:05.000 align:start position:0%\nOld line before seek\n\n" +
		"00:00:12.000 --> 00:00:15.500\n<c>Hello</c> <00:00:12.500>world &amp; friends\nHello world &amp; friends\n\n" +
		"00:00:15.500 --> 00:00:18.000\nHello world &amp; friends\nSecond rolling line\n"

	out, ok := convertAndShiftVTTToSRT([]byte(vtt), 10)
	if !ok {
		t.Fatal("expected converted SRT events")
	}
	text := string(out)
	if strings.Contains(text, "Old line before seek") {
		t.Fatalf("expected cue before startSec to be dropped: %s", text)
	}
	if strings.Contains(text, "<c>") || strings.Contains(text, "<00:00:12.500>") {
		t.Fatalf("expected VTT inline tags stripped: %s", text)
	}
	if !strings.Contains(text, "00:00:02,000 --> 00:00:05,500\nHello world & friends") {
		t.Fatalf("unexpected shifted first cue: %s", text)
	}
	if !strings.Contains(text, "2\n00:00:05,500 --> 00:00:08,000\nSecond rolling line") {
		t.Fatalf("expected rolling duplicate line stripped in second cue: %s", text)
	}
}

func TestFFmpegSubtitlePathAndFormatSelectors(t *testing.T) {
	escaped := escapeFFmpegFilterPath(`C:\temp\my'sub.srt`)
	if !strings.Contains(escaped, `C\:/temp/my`) || !strings.Contains(escaped, `sub.srt`) {
		t.Fatalf("unexpected escaped FFmpeg path: %s", escaped)
	}

	argsPlain := buildYouTubeAVFFmpegArgs("https://v", "https://a", "tcp://1", "tcp://2", 720, 2500000, 30, 0)
	argsSub := buildYouTubeAVFFmpegArgsWithSubtitle("https://v", "https://a", "tcp://1", "tcp://2", 720, 2500000, 30, 0, "/tmp/bm-sub-1.srt", "/tmp/bm-fonts")
	if strings.Contains(strings.Join(argsPlain, " "), "subtitles=filename=") {
		t.Fatal("plain args must not contain subtitles filter")
	}
	subJoined := strings.Join(argsSub, " ")
	for _, want := range []string{
		"setpts=PTS-STARTPTS",
		"subtitles=filename='/tmp/bm-sub-1.srt'",
		"charenc=UTF-8",
		"fontsdir='/tmp/bm-fonts'",
		"force_style='FontName=Go,Bold=1,",
	} {
		if !strings.Contains(subJoined, want) {
			t.Fatalf("subtitle args missing %q: %s", want, subJoined)
		}
	}

	fontsDir, err := ensureEmbeddedSubtitleFontsDir(t.TempDir())
	if err != nil {
		t.Fatalf("ensureEmbeddedSubtitleFontsDir error: %v", err)
	}
	for _, name := range []string{"Go-Regular.ttf", "Go-Bold.ttf"} {
		info, statErr := os.Stat(filepath.Join(fontsDir, name))
		if statErr != nil || info.Size() == 0 {
			t.Fatalf("expected non-empty embedded font %s, err=%v", name, statErr)
		}
	}

	if got := buildYTDLPAudioFormatSelector(""); got != "bestaudio[ext=webm]/bestaudio/best" {
		t.Fatalf("unexpected default audio selector: %s", got)
	}
	if got := buildYTDLPAudioFormatSelector("pt-BR"); !strings.Contains(got, "language=pt-BR") {
		t.Fatalf("unexpected lang audio selector: %s", got)
	}
	if !reflect.DeepEqual(buildYTDLPVideoFormatSelectorWithAudio(720, ""), buildYTDLPVideoFormatSelector(720)) {
		t.Fatal("empty audioLang must preserve exact existing video selector")
	}
	if got := buildYTDLPVideoFormatSelectorWithAudio(720, "en"); !strings.Contains(got, "bestaudio[language=en]") {
		t.Fatalf("unexpected video selector with lang: %s", got)
	}
}

func TestAudioAndSubtitleInteractDisabledByDefault(t *testing.T) {
	e := newPlayerEngine()
	e.cfg.TextChannelID = "chan-1"
	e.voiceChannelID = "voice-1"
	e.current = &QueueTrack{Title: "Video", URL: "https://www.youtube.com/watch?v=abc"}

	if e.cfg.EnableAudioTracks || e.cfg.EnableSubtitles {
		t.Fatal("audio tracks and subtitles must be disabled by default")
	}

	r1 := e.handleInteract(InteractRequest{
		ChannelID:      "chan-1",
		VoiceChannelID: "voice-1",
		Action:         "set_audio",
		Value:          "pt-BR",
	})
	if r1["ok"] != false {
		t.Fatalf("expected set_audio to be rejected when disabled: %+v", r1)
	}

	r2 := e.handleInteract(InteractRequest{
		ChannelID:      "chan-1",
		VoiceChannelID: "voice-1",
		Action:         "set_subtitle",
		Value:          "manual:en",
	})
	if r2["ok"] != false {
		t.Fatalf("expected set_subtitle to be rejected when disabled: %+v", r2)
	}

	e.cfg.EnableAudioTracks = true
	e.cfg.EnableSubtitles = true
	e.cfg.EnableVideoStreaming = true
	e.videoEnabled = true
	e.isPaused = true // avoid spawning real ffmpeg in unit test
	e.audioTracks = []MediaTrackOption{{ID: "pt-BR", Label: "Português (BR)", Lang: "pt-BR"}}
	e.subtitleTracks = []MediaTrackOption{{ID: "manual:en", Label: "English", Lang: "en"}}

	okAudio := e.handleInteract(InteractRequest{
		ChannelID:      "chan-1",
		VoiceChannelID: "voice-1",
		DisplayName:    "Alice",
		Action:         "set_audio",
		Value:          "pt-BR",
	})
	if okAudio["ok"] != true || e.selectedAudioLang != "pt-BR" {
		t.Fatalf("expected set_audio to succeed when enabled: resp=%+v sel=%q", okAudio, e.selectedAudioLang)
	}

	okSub := e.handleInteract(InteractRequest{
		ChannelID:      "chan-1",
		VoiceChannelID: "voice-1",
		DisplayName:    "Alice",
		Action:         "set_subtitle",
		Value:          "manual:en",
	})
	if okSub["ok"] != true || e.selectedSubtitleID != "manual:en" {
		t.Fatalf("expected set_subtitle to succeed when enabled: resp=%+v sel=%q", okSub, e.selectedSubtitleID)
	}

	offSub := e.handleInteract(InteractRequest{
		ChannelID:      "chan-1",
		VoiceChannelID: "voice-1",
		DisplayName:    "Alice",
		Action:         "set_subtitle",
		Value:          "off",
	})
	if offSub["ok"] != true || e.selectedSubtitleID != "" {
		t.Fatalf("expected set_subtitle off to clear selection: resp=%+v sel=%q", offSub, e.selectedSubtitleID)
	}
}
