package main

import (
	"regexp"
	"strings"
)

var bracketed = regexp.MustCompile(`[\(\[][^\)\]]*[\)\]]`)

// coreTitle is a song's title without the uploader's dressing: the
// "Artist - " prefix of video uploads, bracketed suffixes and featured
// artists. A public video search for one song returns many uploads of it
// under different channels ("7clouds", "convar HUN"), which songKey keeps
// apart because the channel stands in for the artist.
func coreTitle(t Track) string {
	title := strings.ToLower(bracketed.ReplaceAllString(t.Title, " "))
	for _, sep := range []string{" - ", " – ", " — "} {
		if i := strings.Index(title, sep); i >= 0 {
			title = title[i+len(sep):]
			break
		}
	}
	for _, sep := range []string{" ft.", " ft ", " feat", " featuring ", " prod"} {
		if i := strings.Index(title, sep); i > 0 {
			title = title[:i]
		}
	}
	return strings.Join(searchWords(title), " ")
}

// distinctSongs keeps one upload per song. A voice request for one song
// otherwise queues its other uploads: "дальше" replays the same song and the
// radio, which only fills at the queue's tail, never starts. An upload is the
// same song when its title contains a kept song's core title as a phrase
// ("Daft Punk : Get Lucky // Grammys Rehearsal"); a short core (one word under
// five letters) must match exactly, so "Ты" does not swallow other songs. An
// artist query keeps its different songs.
func distinctSongs(tracks []Track) []Track {
	var cores [][]string
	out := make([]Track, 0, len(tracks))
	for _, t := range tracks {
		core := strings.Fields(coreTitle(t))
		words := searchWords(t.Title)
		duplicate := false
		for _, kept := range cores {
			if slicesEqual(core, kept) || (len(kept) > 1 || len(kept) == 1 && len([]rune(kept[0])) >= 5) && containsPhrase(words, kept) {
				duplicate = true
				break
			}
		}
		if duplicate {
			continue
		}
		if len(core) > 0 {
			cores = append(cores, core)
		}
		out = append(out, t)
	}
	return out
}

func slicesEqual(a, b []string) bool {
	if len(a) != len(b) || len(a) == 0 {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

func containsPhrase(words, phrase []string) bool {
	for i := 0; i+len(phrase) <= len(words); i++ {
		if slicesEqual(words[i:i+len(phrase)], phrase) {
			return true
		}
	}
	return false
}
