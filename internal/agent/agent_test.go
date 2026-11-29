package agent

import (
	"testing"
	"time"

	"github.com/prvrtl/psnap/internal/psn"
)

func at(min int) time.Time { return time.Date(2026, 11, 28, 12, min, 0, 0, time.UTC) }

func TestAdvance(t *testing.T) {
	fresh := []psn.Capture{
		{ID: "a", Uploaded: at(1)},
		{ID: "b", Uploaded: at(2)},
		{ID: "c", Uploaded: at(3)},
	}
	tests := []struct {
		name    string
		pending map[string]bool
		want    time.Time
	}{
		{"all done", nil, at(3)},
		{"newest failed", map[string]bool{"c": true}, at(2)},
		{"middle failed", map[string]bool{"b": true}, at(1)},
		{"oldest failed", map[string]bool{"a": true}, at(0)},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := advance(at(0), fresh, tt.pending); !got.Equal(tt.want) {
				t.Errorf("advance = %v, want %v", got, tt.want)
			}
		})
	}
}

func TestAdvanceNeverMovesBack(t *testing.T) {
	fresh := []psn.Capture{{ID: "a", Uploaded: at(5)}}
	if got := advance(at(10), fresh, nil); !got.Equal(at(10)) {
		t.Errorf("advance = %v, want %v", got, at(10))
	}
}

func TestFileName(t *testing.T) {
	c := psn.Capture{
		ID:       "psn0123456789abcdef0123456789abcdef",
		Game:     `Marvel's Spider-Man 2: "Deluxe"`,
		Uploaded: time.Date(2026, 11, 28, 22, 33, 18, 0, time.UTC),
		URL:      "https://cdn.example/x/screenshotUrl.jpg?sig=1",
	}
	want := "Marvel's Spider-Man 2 - Deluxe_2026-11-28_22-33-18_89abcdef.jpg"
	if got := FileName(c); got != want {
		t.Errorf("FileName = %q, want %q", got, want)
	}
}

func TestExt(t *testing.T) {
	tests := []struct {
		url, fileType, want string
	}{
		{"https://cdn/x/master_playlist.mp4", "WEBM", "mp4"},
		{"https://cdn/x/screenshotUrl.jpg?a=b", "JPEG", "jpg"},
		{"", "JPEG", "jpg"},
		{"", "PNG", "png"},
	}
	for _, tt := range tests {
		if got := ext(psn.Capture{URL: tt.url, FileType: tt.fileType}); got != tt.want {
			t.Errorf("ext(%q, %q) = %q, want %q", tt.url, tt.fileType, got, tt.want)
		}
	}
}
