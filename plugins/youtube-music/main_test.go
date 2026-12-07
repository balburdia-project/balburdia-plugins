package main

import (
	"reflect"
	"testing"
)

func TestClassifyYouTubeTarget(t *testing.T) {
	cases := []struct {
		name             string
		input            string
		wantTarget       string
		wantIsURL        bool
		wantExplicitList bool
		wantListID       string
	}{
		{
			name:             "watch URL with real PL playlist",
			input:            "https://www.youtube.com/watch?v=vid11111111&list=PL0000000000000000",
			wantTarget:       "https://www.youtube.com/playlist?list=PL0000000000000000",
			wantIsURL:        true,
			wantExplicitList: true,
			wantListID:       "PL0000000000000000",
		},
		{
			name:             "direct playlist URL",
			input:            "https://www.youtube.com/playlist?list=PL0000000000000000",
			wantTarget:       "https://www.youtube.com/playlist?list=PL0000000000000000",
			wantIsURL:        true,
			wantExplicitList: true,
			wantListID:       "PL0000000000000000",
		},
		{
			name:             "youtube music watch URL with OLAK album playlist",
			input:            "https://music.youtube.com/watch?v=abc123&list=OLAK5uy_test123",
			wantTarget:       "https://www.youtube.com/playlist?list=OLAK5uy_test123",
			wantIsURL:        true,
			wantExplicitList: true,
			wantListID:       "OLAK5uy_test123",
		},
		{
			name:             "youtu.be short URL with PL playlist",
			input:            "https://youtu.be/abc123?list=PL0000000000000000",
			wantTarget:       "https://www.youtube.com/playlist?list=PL0000000000000000",
			wantIsURL:        true,
			wantExplicitList: true,
			wantListID:       "PL0000000000000000",
		},
		{
			name:             "watch URL with RD radio mix preserves full URL and expands",
			input:            "https://www.youtube.com/watch?v=vid22222222&list=RDvid22222222&start_radio=1",
			wantTarget:       "https://www.youtube.com/watch?v=vid22222222&list=RDvid22222222&start_radio=1",
			wantIsURL:        true,
			wantExplicitList: true,
			wantListID:       "RDvid22222222",
		},
		{
			name:             "watch URL with RDAT radio mix preserves full URL and expands",
			input:            "https://www.youtube.com/watch?v=vid33333333&list=RDAT0000000000&start_radio=1",
			wantTarget:       "https://www.youtube.com/watch?v=vid33333333&list=RDAT0000000000&start_radio=1",
			wantIsURL:        true,
			wantExplicitList: true,
			wantListID:       "RDAT0000000000",
		},
		{
			name:             "watch URL without list stays single video",
			input:            "https://www.youtube.com/watch?v=vid22222222",
			wantTarget:       "https://www.youtube.com/watch?v=vid22222222",
			wantIsURL:        true,
			wantExplicitList: false,
			wantListID:       "",
		},
		{
			name:             "youtu.be single video without list stays single video",
			input:            "https://youtu.be/vid22222222?si=abcdef",
			wantTarget:       "https://youtu.be/vid22222222?si=abcdef",
			wantIsURL:        true,
			wantExplicitList: false,
			wantListID:       "",
		},
		{
			name:             "plain search text uses ytsearch1",
			input:            "bon jovi its my life",
			wantTarget:       "ytsearch1:bon jovi its my life",
			wantIsURL:        false,
			wantExplicitList: false,
			wantListID:       "",
		},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			gotTarget, gotIsURL, gotExplicitList, gotListID := classifyYouTubeTarget(tc.input)
			if gotTarget != tc.wantTarget {
				t.Fatalf("target mismatch: got %q, want %q", gotTarget, tc.wantTarget)
			}
			if gotIsURL != tc.wantIsURL {
				t.Fatalf("isURL mismatch: got %v, want %v", gotIsURL, tc.wantIsURL)
			}
			if gotExplicitList != tc.wantExplicitList {
				t.Fatalf("isExplicitPlaylist mismatch: got %v, want %v", gotExplicitList, tc.wantExplicitList)
			}
			if gotListID != tc.wantListID {
				t.Fatalf("listID mismatch: got %q, want %q", gotListID, tc.wantListID)
			}
		})
	}
}

func TestNormalizeCookiesContent(t *testing.T) {
	raw := "\uFEFF\r\n\r\n# Netscape HTTP Cookie File\r\n.youtube.com\tTRUE\t/\tTRUE\t0\tSID\tabc\r\n"
	got := normalizeCookiesContent(raw)
	want := "# Netscape HTTP Cookie File\n.youtube.com\tTRUE\t/\tTRUE\t0\tSID\tabc\n"
	if got != want {
		t.Fatalf("normalizeCookiesContent mismatch:\ngot:  %q\nwant: %q", got, want)
	}
	if empty := normalizeCookiesContent("\uFEFF \r\n\t "); empty != "" {
		t.Fatalf("expected empty string for whitespace cookies, got %q", empty)
	}
}

func TestIsYouTubeAgeRestrictedError(t *testing.T) {
	if !isYouTubeAgeRestrictedError("ERROR: [youtube] F3E-FrMU580: Sign in to confirm your age. This video may be inappropriate for some users.") {
		t.Fatalf("expected age-restricted error to match")
	}
	if !isYouTubeAgeRestrictedError("Video is age-restricted and only available on YouTube.") {
		t.Fatalf("expected explicit age-restricted string to match")
	}
	if isYouTubeAgeRestrictedError("ERROR: [youtube] xyz: Video unavailable") {
		t.Fatalf("did not expect unrelated unavailable error to match")
	}
}

func TestBuildYTDLPRuntimeFlags(t *testing.T) {
	modernHelp := "... --js-runtimes RUNTIMES ... --remote-components COMPONENTS ..."
	if got := buildYTDLPRuntimeFlags(modernHelp, false, true); !reflect.DeepEqual(got, []string{"--js-runtimes", "node", "--remote-components", "ejs:github"}) {
		t.Fatalf("node-only mismatch: got %v", got)
	}
	if got := buildYTDLPRuntimeFlags(modernHelp, true, false); !reflect.DeepEqual(got, []string{"--js-runtimes", "deno", "--remote-components", "ejs:github"}) {
		t.Fatalf("deno-only mismatch: got %v", got)
	}
	legacyHelp := "Usage: yt-dlp [OPTIONS] URL\n  --cookies FILE\n"
	if got := buildYTDLPRuntimeFlags(legacyHelp, true, true); len(got) != 0 {
		t.Fatalf("expected empty flags for older yt-dlp without --js-runtimes, got %v", got)
	}
	if got := buildYTDLPRuntimeFlags(modernHelp, false, false); len(got) != 0 {
		t.Fatalf("expected empty flags when no runtime installed, got %v", got)
	}
}
