package main

import (
	"reflect"
	"strings"
	"testing"
)

func makeTestTracks(titles ...string) []QueueTrack {
	out := make([]QueueTrack, len(titles))
	for i, title := range titles {
		out[i] = QueueTrack{
			Title:         title,
			Artist:        "Artist",
			DurationSec:   180,
			DurationLabel: "03:00",
			URL:           "https://www.youtube.com/watch?v=" + title,
		}
	}
	return out
}

func queueTitles(q []QueueTrack) []string {
	out := make([]string, len(q))
	for i, t := range q {
		out[i] = t.Title
	}
	return out
}

func TestMoveQueueItem(t *testing.T) {
	base := makeTestTracks("A", "B", "C", "D")

	moved, ok := moveQueueItem(base, 3, 0)
	if !ok {
		t.Fatal("expected moveQueueItem(3, 0) to succeed")
	}
	if !reflect.DeepEqual(queueTitles(moved), []string{"D", "A", "B", "C"}) {
		t.Fatalf("unexpected order after moving last to top: %v", queueTitles(moved))
	}
	if !reflect.DeepEqual(queueTitles(base), []string{"A", "B", "C", "D"}) {
		t.Fatalf("moveQueueItem mutated original slice: %v", queueTitles(base))
	}

	movedDown, ok := moveQueueItem(base, 1, 3)
	if !ok || !reflect.DeepEqual(queueTitles(movedDown), []string{"A", "C", "D", "B"}) {
		t.Fatalf("unexpected order after moving down: ok=%v order=%v", ok, queueTitles(movedDown))
	}

	movedUp, ok := moveQueueItem(base, 2, 1)
	if !ok || !reflect.DeepEqual(queueTitles(movedUp), []string{"A", "C", "B", "D"}) {
		t.Fatalf("unexpected order after moving up: ok=%v order=%v", ok, queueTitles(movedUp))
	}

	if _, ok := moveQueueItem(base, 1, 1); ok {
		t.Fatal("expected same-index move to return ok=false")
	}
	if _, ok := moveQueueItem(base, -1, 2); ok {
		t.Fatal("expected negative from index to return ok=false")
	}
	if _, ok := moveQueueItem(base, 0, 4); ok {
		t.Fatal("expected out-of-bounds to index to return ok=false")
	}
}

func TestQueueInteractActions(t *testing.T) {
	e := newPlayerEngine()
	e.cfg.TextChannelID = "chan-1"
	e.voiceChannelID = "voice-1"
	e.queue = makeTestTracks("T1", "T2", "T3", "T4", "T5")
	e.current = &QueueTrack{Title: "Now", Artist: "Host"}

	// queue_list works without VoiceChannelID and returns the full queue
	listResp := e.handleInteract(InteractRequest{
		ChannelID: "chan-1",
		Action:    "queue_list",
	})
	if listResp["ok"] != true {
		t.Fatalf("expected queue_list ok=true, got %+v", listResp)
	}
	items, ok := listResp["queue"].([]BotCardQueueItem)
	if !ok || len(items) != 5 || listResp["queue_total"] != 5 {
		t.Fatalf("unexpected queue_list payload: %+v", listResp)
	}
	if items[4].Index != 4 || items[4].Title != "T5" {
		t.Fatalf("unexpected last queue item: %+v", items[4])
	}

	// shuffle stays non-toggleable (e.shuffle always false) across repeated calls
	shuf1 := e.handleInteract(InteractRequest{
		ChannelID:      "chan-1",
		VoiceChannelID: "voice-1",
		DisplayName:    "Thalison",
		Action:         "shuffle",
	})
	if shuf1["ok"] != true || e.shuffle {
		t.Fatalf("expected shuffle one-shot with e.shuffle=false, got resp=%+v shuffle=%v", shuf1, e.shuffle)
	}
	if !strings.HasPrefix(e.statusNote, "Fila embaralhada por ") {
		t.Fatalf("unexpected shuffle statusNote: %q", e.statusNote)
	}
	shuf2 := e.handleInteract(InteractRequest{
		ChannelID:      "chan-1",
		VoiceChannelID: "voice-1",
		DisplayName:    "Thalison",
		Action:         "shuffle",
	})
	if shuf2["ok"] != true || e.shuffle {
		t.Fatalf("expected second shuffle to stay false, got resp=%+v shuffle=%v", shuf2, e.shuffle)
	}

	// Reset known order to verify move_top and move_to precisely
	e.queue = makeTestTracks("T1", "T2", "T3", "T4", "T5")

	topResp := e.handleInteract(InteractRequest{
		ChannelID:      "chan-1",
		VoiceChannelID: "voice-1",
		DisplayName:    "Alice",
		Action:         "queue_move_top",
		Value:          "4",
	})
	if topResp["ok"] != true {
		t.Fatalf("expected queue_move_top ok=true, got %+v", topResp)
	}
	if !reflect.DeepEqual(queueTitles(e.queue), []string{"T5", "T1", "T2", "T3", "T4"}) {
		t.Fatalf("unexpected order after queue_move_top: %v", queueTitles(e.queue))
	}
	if e.statusNote != "Movida para proxima: T5 (Alice)" {
		t.Fatalf("unexpected move_top statusNote: %q", e.statusNote)
	}

	moveResp := e.handleInteract(InteractRequest{
		ChannelID:      "chan-1",
		VoiceChannelID: "voice-1",
		DisplayName:    "Bob",
		Action:         "queue_move_to",
		Value:          "0:2",
	})
	if moveResp["ok"] != true {
		t.Fatalf("expected queue_move_to ok=true, got %+v", moveResp)
	}
	if !reflect.DeepEqual(queueTitles(e.queue), []string{"T1", "T2", "T5", "T3", "T4"}) {
		t.Fatalf("unexpected order after queue_move_to: %v", queueTitles(e.queue))
	}
	if e.statusNote != "Faixa movida para #3: T5 (Bob)" {
		t.Fatalf("unexpected move_to statusNote: %q", e.statusNote)
	}
}
