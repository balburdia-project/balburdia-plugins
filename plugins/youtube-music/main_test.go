package main

import "testing"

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
			input:            "https://www.youtube.com/watch?v=9qw5ghJZgTs&list=PLekgd-YHimc51UP9SbQUjSjcfbvzGf031",
			wantTarget:       "https://www.youtube.com/playlist?list=PLekgd-YHimc51UP9SbQUjSjcfbvzGf031",
			wantIsURL:        true,
			wantExplicitList: true,
			wantListID:       "PLekgd-YHimc51UP9SbQUjSjcfbvzGf031",
		},
		{
			name:             "direct playlist URL",
			input:            "https://www.youtube.com/playlist?list=PLekgd-YHimc51UP9SbQUjSjcfbvzGf031",
			wantTarget:       "https://www.youtube.com/playlist?list=PLekgd-YHimc51UP9SbQUjSjcfbvzGf031",
			wantIsURL:        true,
			wantExplicitList: true,
			wantListID:       "PLekgd-YHimc51UP9SbQUjSjcfbvzGf031",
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
			input:            "https://youtu.be/abc123?list=PLekgd-YHimc51UP9SbQUjSjcfbvzGf031",
			wantTarget:       "https://www.youtube.com/playlist?list=PLekgd-YHimc51UP9SbQUjSjcfbvzGf031",
			wantIsURL:        true,
			wantExplicitList: true,
			wantListID:       "PLekgd-YHimc51UP9SbQUjSjcfbvzGf031",
		},
		{
			name:             "watch URL with RD radio mix preserves full URL and expands",
			input:            "https://www.youtube.com/watch?v=tupuZFm3jo8&list=RDtupuZFm3jo8&start_radio=1",
			wantTarget:       "https://www.youtube.com/watch?v=tupuZFm3jo8&list=RDtupuZFm3jo8&start_radio=1",
			wantIsURL:        true,
			wantExplicitList: true,
			wantListID:       "RDtupuZFm3jo8",
		},
		{
			name:             "watch URL with RDAT radio mix preserves full URL and expands",
			input:            "https://www.youtube.com/watch?v=tm9GpM3lV3s&list=RDATfdcGhvbmsz&start_radio=1",
			wantTarget:       "https://www.youtube.com/watch?v=tm9GpM3lV3s&list=RDATfdcGhvbmsz&start_radio=1",
			wantIsURL:        true,
			wantExplicitList: true,
			wantListID:       "RDATfdcGhvbmsz",
		},
		{
			name:             "watch URL without list stays single video",
			input:            "https://www.youtube.com/watch?v=tupuZFm3jo8",
			wantTarget:       "https://www.youtube.com/watch?v=tupuZFm3jo8",
			wantIsURL:        true,
			wantExplicitList: false,
			wantListID:       "",
		},
		{
			name:             "youtu.be single video without list stays single video",
			input:            "https://youtu.be/tupuZFm3jo8?si=abcdef",
			wantTarget:       "https://youtu.be/tupuZFm3jo8?si=abcdef",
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
