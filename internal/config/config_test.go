package config

import "testing"

func TestFolderChangeNote(t *testing.T) {
	tests := []struct {
		name           string
		oldDir, newDir string
		synced         bool
		want           string
	}{
		{"moved after a sync", "/Volumes/A/PS5", "/Volumes/B/PS5", true,
			"New captures go to /Volumes/B/PS5. Ones already downloaded stay in /Volumes/A/PS5; move them yourself if you like."},
		{"same folder", "/Volumes/A/PS5", "/Volumes/A/PS5/", true, ""},
		{"never synced", "/Volumes/A/PS5", "/Volumes/B/PS5", false, ""},
		{"no previous folder", "", "/Volumes/B/PS5", true, ""},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := FolderChangeNote(tt.oldDir, tt.newDir, tt.synced); got != tt.want {
				t.Errorf("FolderChangeNote(%q, %q, %v) = %q, want %q", tt.oldDir, tt.newDir, tt.synced, got, tt.want)
			}
		})
	}
}
