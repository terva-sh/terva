package modes

import "testing"

// A boot notice joins the status line on its own row, and never replaces
// what launch put there, such as the jail notice.
func TestWithBootNoticeKeepsTheLaunchNotice(t *testing.T) {
	cases := []struct{ status, notice, want string }{
		{"", "", ""},
		{"jail is off", "", "jail is off"},
		{"", "large log", "large log"},
		{"jail is off", "large log", "jail is off\nlarge log"},
	}
	for _, c := range cases {
		if got := withBootNotice(c.status, c.notice); got != c.want {
			t.Errorf("withBootNotice(%q, %q) = %q; want %q", c.status, c.notice, got, c.want)
		}
	}
}
