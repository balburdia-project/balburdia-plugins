package main

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
)

func TestDetectMusicSource(t *testing.T) {
	cases := []struct {
		input string
		want  string
	}{
		{"Linkin Park Numb", sourceYouTube},
		{"https://www.youtube.com/watch?v=dQw4w9WgXcQ", sourceYouTube},
		{"https://music.youtube.com/watch?v=dQw4w9WgXcQ", sourceYouTube},
		{"https://youtu.be/dQw4w9WgXcQ", sourceYouTube},
		{"https://open.spotify.com/track/4uLU6hMCjMI75M1A2tKUQC", sourceSpotify},
		{"https://open.spotify.com/intl-pt/playlist/37i9dQZF1DXcBWIGoYBM5M", sourceSpotify},
		{"https://www.deezer.com/br/album/302127", sourceDeezer},
		{"https://music.apple.com/br/album/test/123456?i=789", sourceAppleMusic},
		{"https://soundcloud.com/artist/sets/my-set", sourceSoundCloud},
		{"https://artist.bandcamp.com/album/cool-album", sourceBandcamp},
		{"https://radio.example.com/stream.mp3?token=abc", sourceDirect},
		{"https://cdn.example.com/live/playlist.m3u8", sourceDirect},
		{"https://example.com/unknown-page", ""},
	}
	for _, tc := range cases {
		if got := detectMusicSource(tc.input); got != tc.want {
			t.Errorf("detectMusicSource(%q) = %q, want %q", tc.input, got, tc.want)
		}
	}
}

func TestIsDirectAudioStreamURLAndPlaylists(t *testing.T) {
	if !isDirectAudioStreamURL("https://example.com/audio/song.opus?exp=1") {
		t.Fatal("expected .opus URL to be direct audio")
	}
	if isDirectAudioStreamURL("https://www.youtube.com/watch?v=abc.mp3") {
		t.Fatal("youtube URL must never be treated as direct audio")
	}
	if !isSoundCloudOrBandcampPlaylist("https://soundcloud.com/user/sets/chill") {
		t.Fatal("expected soundcloud /sets/ to be playlist")
	}
	if !isSoundCloudOrBandcampPlaylist("https://demo.bandcamp.com/album/record") {
		t.Fatal("expected bandcamp /album/ to be playlist")
	}
	if isSoundCloudOrBandcampPlaylist("https://demo.bandcamp.com/track/single") {
		t.Fatal("bandcamp /track/ should not be playlist")
	}
}

func TestIsYouTubeTarget(t *testing.T) {
	if !isYouTubeTarget("ytsearch1:foo bar") {
		t.Fatal("ytsearch should be YouTube target")
	}
	if !isYouTubeTarget("https://music.youtube.com/watch?v=123") {
		t.Fatal("music.youtube.com should be YouTube target")
	}
	if isYouTubeTarget("https://soundcloud.com/artist/track") {
		t.Fatal("soundcloud should not be YouTube target")
	}
	if isYouTubeTarget("https://radio.example.com/live.mp3") {
		t.Fatal("direct stream should not be YouTube target")
	}
}

func TestResolveDeezerURL(t *testing.T) {
	var srv *httptest.Server
	srv = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/track/111":
			fmt.Fprint(w, `{"title":"Numb","duration":185,"artist":{"name":"Linkin Park"},"album":{"cover_big":"https://img/numb.jpg"}}`)
		case "/playlist/222/tracks":
			if r.URL.Query().Get("index") == "2" {
				fmt.Fprint(w, `{"data":[{"title":"Track 3","duration":200,"artist":{"name":"Artist C"},"album":{"cover_medium":"https://img/3.jpg"}}]}`)
			} else {
				fmt.Fprintf(w, `{"data":[{"title":"Track 1","duration":180,"artist":{"name":"Artist A"},"album":{"cover_big":"https://img/1.jpg"}},{"title":"Track 2","duration":190,"artist":{"name":"Artist B"},"album":{"cover_big":"https://img/2.jpg"}}],"next":"%s/playlist/222/tracks?index=2"}`, srv.URL)
			}
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	oldBase := deezerAPIBase
	deezerAPIBase = srv.URL
	defer func() { deezerAPIBase = oldBase }()

	tracks, err := resolveDeezerURL("https://www.deezer.com/br/track/111", "alice", 10)
	if err != nil || len(tracks) != 1 {
		t.Fatalf("track resolve failed: len=%d err=%v", len(tracks), err)
	}
	if tracks[0].Source != sourceDeezer || tracks[0].URL != "" || tracks[0].SearchQuery != "Linkin Park - Numb" || tracks[0].DurationSec != 185 {
		t.Fatalf("unexpected track: %+v", tracks[0])
	}

	pl, err := resolveDeezerURL("https://www.deezer.com/playlist/222", "bob", 10)
	if err != nil || len(pl) != 3 {
		t.Fatalf("playlist resolve failed: len=%d err=%v", len(pl), err)
	}
	if pl[2].Title != "Track 3" || pl[2].Thumbnail != "https://img/3.jpg" {
		t.Fatalf("unexpected paginated track: %+v", pl[2])
	}

	limited, err := resolveDeezerURL("https://www.deezer.com/playlist/222", "bob", 2)
	if err != nil || len(limited) != 2 {
		t.Fatalf("playlist maxItems failed: len=%d err=%v", len(limited), err)
	}
}

func TestResolveSpotifyURL_EmbedAndFallback(t *testing.T) {
	spotifyThumbCacheMu.Lock()
	spotifyThumbCache = make(map[string]string)
	spotifyThumbCacheMu.Unlock()

	oembedHits := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/embed/playlist/abc123":
			fmt.Fprint(w, `<html><head><script id="__NEXT_DATA__" type="application/json">{"props":{"pageProps":{"state":{"data":{"entity":{"type":"playlist","name":"My Mix","coverArt":{"sources":[{"url":"https://i.scdn.co/small.jpg","width":300},{"url":"https://i.scdn.co/big.jpg","width":640}]},"trackList":[{"uri":"spotify:track:sp1","title":"Song One","subtitle":"Band A,\u00a0Band B","duration":210000},{"uri":"spotify:track:sp2","title":"Song Two","subtitle":"Solo C","duration":195000}]}}}}}}</script></head></html>`)
		case "/embed/track/fallback1":
			http.Error(w, "blocked", http.StatusForbidden)
		case "/oembed":
			oembedHits++
			if r.URL.Query().Get("url") == "https://open.spotify.com/track/sp1" {
				fmt.Fprint(w, `{"title":"Song One","author_name":"Band A","thumbnail_url":"https://i.scdn.co/sp1.jpg"}`)
				return
			}
			fmt.Fprint(w, `{"title":"Fallback Song","author_name":"Fallback Artist","thumbnail_url":"https://i.scdn.co/fb.jpg"}`)
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	oldBase := spotifyBase
	spotifyBase = srv.URL
	defer func() { spotifyBase = oldBase }()

	pl, err := resolveSpotifyURL("https://open.spotify.com/intl-pt/playlist/abc123", "alice", 10)
	if err != nil || len(pl) != 2 {
		t.Fatalf("spotify playlist failed: len=%d err=%v", len(pl), err)
	}
	if pl[0].Artist != "Band A, Band B" || pl[0].DurationSec != 210 || pl[0].Thumbnail != "https://i.scdn.co/big.jpg" || pl[0].Source != sourceSpotify {
		t.Fatalf("unexpected spotify item: %+v", pl[0])
	}
	if pl[0].SourceTrackID != "sp1" || !pl[0].CoverFallback {
		t.Fatalf("expected SourceTrackID=sp1 and CoverFallback=true, got %+v", pl[0])
	}

	hitsBefore := oembedHits
	if got := fetchSpotifyTrackThumbnail("sp1"); got != "https://i.scdn.co/sp1.jpg" {
		t.Fatalf("fetchSpotifyTrackThumbnail(sp1) = %q, want sp1.jpg", got)
	}
	if got := fetchSpotifyTrackThumbnail("sp1"); got != "https://i.scdn.co/sp1.jpg" {
		t.Fatalf("cached fetchSpotifyTrackThumbnail(sp1) = %q, want sp1.jpg", got)
	}
	if oembedHits != hitsBefore+1 {
		t.Fatalf("expected /oembed cache hit (hits=%d, want %d)", oembedHits, hitsBefore+1)
	}

	fb, err := resolveSpotifyURL("https://open.spotify.com/track/fallback1", "bob", 10)
	if err != nil || len(fb) != 1 {
		t.Fatalf("spotify fallback failed: len=%d err=%v", len(fb), err)
	}
	if fb[0].Title != "Fallback Song" || fb[0].SearchQuery != "Fallback Artist - Fallback Song" {
		t.Fatalf("unexpected spotify fallback track: %+v", fb[0])
	}
}

func TestResolveAppleMusicURL_LookupAndPlaylist(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/lookup" {
			fmt.Fprint(w, `{"results":[{"wrapperType":"collection"},{"wrapperType":"track","kind":"song","trackName":"Yellow","artistName":"Coldplay","trackTimeMillis":266000,"artworkUrl100":"https://is1-ssl.mzstatic.com/image/thumb/100x100bb.jpg"}]}`)
			return
		}
		http.NotFound(w, r)
	}))
	defer srv.Close()

	oldBase := itunesLookupBase
	itunesLookupBase = srv.URL
	defer func() { itunesLookupBase = oldBase }()

	tracks, err := resolveAppleMusicURL("https://music.apple.com/br/album/parachutes/1122782080?i=1122782283", "alice", 10)
	if err != nil || len(tracks) != 1 {
		t.Fatalf("apple lookup failed: len=%d err=%v", len(tracks), err)
	}
	if tracks[0].Title != "Yellow" || tracks[0].DurationSec != 266 || tracks[0].Thumbnail != "https://is1-ssl.mzstatic.com/image/thumb/600x600bb.jpg" {
		t.Fatalf("unexpected apple track: %+v", tracks[0])
	}

	if got := parseISO8601Duration("PT1H2M3S"); got != 3723 {
		t.Fatalf("parseISO8601Duration = %d, want 3723", got)
	}
	if got := parseISO8601Duration("PT3M45S"); got != 225 {
		t.Fatalf("parseISO8601Duration = %d, want 225", got)
	}

	html := `<script type="application/ld+json">{"@type":"MusicPlaylist","image":"https://img/pl/100x100bb.jpg","track":[{"name":"One","byArtist":{"name":"U2"},"duration":"PT4M36S"}]}</script>`
	plTracks := parseAppleMusicPlaylistHTML(html, "bob", 10)
	if len(plTracks) != 1 || plTracks[0].Artist != "U2" || plTracks[0].DurationSec != 276 || plTracks[0].Thumbnail != "https://img/pl/600x600bb.jpg" {
		t.Fatalf("unexpected apple playlist track: %+v", plTracks)
	}
}

func TestPickBestYouTubeCandidate(t *testing.T) {
	track := QueueTrack{Title: "Numb", Artist: "Linkin Park", DurationSec: 185}
	candidates := []ytSearchCandidate{
		{Title: "Linkin Park - Numb (Live in Texas)", Channel: "RandomFan", DurationSec: 210, URL: "https://youtube.com/watch?v=live"},
		{Title: "Numb (Slowed + Reverb 1 hour)", Channel: "Edits", DurationSec: 3600, URL: "https://youtube.com/watch?v=slowed"},
		{Title: "Numb", Channel: "Linkin Park - Topic", DurationSec: 186, URL: "https://youtube.com/watch?v=topic"},
		{Title: "Numb Cover Acoustic", Channel: "Singer", DurationSec: 184, URL: "https://youtube.com/watch?v=cover"},
	}

	best, ok := pickBestYouTubeCandidate(track, candidates)
	if !ok {
		t.Fatal("expected a candidate to be picked")
	}
	if best.URL != "https://youtube.com/watch?v=topic" {
		t.Fatalf("picked %q, want topic official audio", best.URL)
	}

	liveReq := QueueTrack{Title: "Numb (Live)", Artist: "Linkin Park", DurationSec: 210}
	bestLive, ok := pickBestYouTubeCandidate(liveReq, candidates)
	if !ok || bestLive.URL != "https://youtube.com/watch?v=live" {
		t.Fatalf("expected live version when requested, got %+v", bestLive)
	}
}
