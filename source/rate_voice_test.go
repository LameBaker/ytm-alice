package main

import "testing"

func TestRateVoicePhrases(t *testing.T) {
	for _, tc := range []struct{ phrase, action string }{
		{"Алиса, лайк", "like"}, {"поставь лайк", "like"}, {"Мне нравится!", "like"}, {"лайкни песню", "like"},
		{"дизлайк", "dislike"}, {"Алиса, мне не нравится", "dislike"}, {"не нравится", "dislike"},
		{"нравится", "like"}, {"мне нравится эта песня", "like"}, {"лайкни эту песню", "like"},
		{"не нравится этот трек", "dislike"}, {"дизлайкни", "dislike"}, {"поставь дизлайк", "dislike"},
	} {
		a, _, ok := voiceAction(tc.phrase)
		if !ok || a != tc.action {
			t.Errorf("%q: got %q %v, want %q", tc.phrase, a, ok, tc.action)
		}
		if !personalAction(a, "") {
			t.Errorf("%q: %q must use the speaker's account", tc.phrase, a)
		}
	}
	if a, _, ok := voiceAction("мне нравится эта погода"); ok {
		t.Errorf("phrase with object taken as %q", a)
	}
	if !tvServes("like/like", map[string]any{"target": map[string]any{"videoId": "x"}}) || !tvServes("like/dislike", nil) {
		t.Error("TV login must serve like/dislike")
	}
}
