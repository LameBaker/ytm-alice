package main

import "testing"

func TestDistinctSongsDropsUploadsOfOneSong(t *testing.T) {
	in := []Track{
		{ID: "a", Artists: "Daft Punk", Title: "Daft Punk - Get Lucky (Official Audio) ft. Pharrell Williams, Nile Rodgers"},
		{ID: "b", Artists: "convar HUN", Title: "Daft Punk - Get Lucky (Official Video) feat. Pharrell Williams and Nile Rodgers"},
		{ID: "c", Artists: "7clouds", Title: "Daft Punk - Get Lucky (Lyrics) ft. Pharrell Williams, Nile Rodgers"},
		{ID: "d", Artists: "nTOURIST", Title: "Daft Punk - 'Get Lucky' (10 min loop)"},
		{ID: "e", Artists: "Daft Punk – Archives", Title: "Daft Punk : Get Lucky // Grammys Rehearsal (HD)"},
		{ID: "f", Artists: "greene142", Title: "Daft Punk - Get Lucky (feat. Pharrell Williams) ( Extended ) -HQ-"},
	}
	got := distinctSongs(in)
	if len(got) != 1 || got[0].ID != "a" {
		t.Fatalf("got %+v", got)
	}
}

func TestDistinctSongsKeepsArtistSongs(t *testing.T) {
	in := []Track{
		{ID: "a", Artists: "Linkin Park", Title: "Numb"},
		{ID: "b", Artists: "Linkin Park", Title: "In the End"},
		{ID: "c", Artists: "Linkin Park", Title: "Numb (Official Music Video) [4K UPGRADE]"},
		{ID: "d", Artists: "Каста", Title: "Наши люди (Стэпман Remix 2023)"},
	}
	got := distinctSongs(in)
	if len(got) != 3 || got[0].ID != "a" || got[1].ID != "b" || got[2].ID != "d" {
		t.Fatalf("got %+v", got)
	}
}

func TestDistinctSongsShortTitleNeedsExactMatch(t *testing.T) {
	in := []Track{
		{ID: "a", Artists: "Artist", Title: "Ты"},
		{ID: "b", Artists: "Artist", Title: "Ты и я"},
		{ID: "c", Artists: "Other", Title: "Artist - Ты (Official Video)"},
	}
	got := distinctSongs(in)
	if len(got) != 2 || got[0].ID != "a" || got[1].ID != "b" {
		t.Fatalf("got %+v", got)
	}
}
