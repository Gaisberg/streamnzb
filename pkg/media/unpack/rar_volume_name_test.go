package unpack

import (
	"context"
	"io"
	"testing"
)

func TestIsRarVolumeName(t *testing.T) {
	for name, want := range map[string]bool{
		"release.rar":                         true,
		"release.part01.rar":                  true,
		"release.part1.rar.1":                 true,
		"release.part007":                     true,
		"release.part12.bin":                  true,
		"release.r00":                         true,
		"release.001":                         true,
		"peppa.pig.s01e01.birthday.party.mkv": false,
		"show.s01e01.showdown.part.1.mkv":     false,
		"movie.part1.2010.mkv":                false,
		"movie.part1.mkv":                     false,
		"show.s01e01.birthday.party-grp":      false,
		"movie.mkv":                           false,
	} {
		if got := isRarVolumeName(name); got != want {
			t.Errorf("%s: got %v, want %v", name, got, want)
		}
	}
}

// A video whose title has ".Part" in it is opened as the file it is, without
// being read as an archive first.
func TestTitleWithPartInItIsNotScannedAsRAR(t *testing.T) {
	const name = "Peppa.Pig.S01E01.My.Birthday.Party.1080p.mkv"
	files := []UnpackableFile{&memoryUnpackableFile{name: name, data: []byte("video")}}
	if got := filterRarFiles(files); len(got) != 0 {
		t.Fatalf("%s was taken for a RAR volume", name)
	}
	stream, got, _, _, err := GetMediaStreamForEpisode(context.Background(), files, nil, "", EpisodeTarget{Season: 1, Episode: 1})
	if err != nil || got != name {
		t.Fatalf("opened %q, err %v; want the episode", got, err)
	}
	defer stream.Close()
	if data, err := io.ReadAll(stream); err != nil || string(data) != "video" {
		t.Fatalf("read %q, err %v", data, err)
	}
}
