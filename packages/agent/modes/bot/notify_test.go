package bot

import "testing"

func TestConnectNotice(t *testing.T) {
	cases := []struct {
		provider, model, want string
	}{
		{"dotai", "glm-5.3-flash", "Zot terhubung — dotai/glm-5.3-flash"},
		{"numes", "deepseek/deepseek-v4.1-flash:free", "Zot terhubung — numes/deepseek/deepseek-v4.1-flash:free"},
		{"", "", "Zot terhubung"},
		{"dotai", "", "Zot terhubung"},
		{"", "glm-5.3-flash", "Zot terhubung"},
	}
	for _, c := range cases {
		if got := ConnectNotice(c.provider, c.model); got != c.want {
			t.Errorf("ConnectNotice(%q, %q) = %q, want %q", c.provider, c.model, got, c.want)
		}
	}
}
