package fabric

import "testing"

func TestWithoutClipboard(t *testing.T) {
	for _, c := range []struct{ name, in, want string }{
		{"none", "plain\r\n", "plain\r\n"},
		{"ST", "a\x1b]52;c;aGk=\x1b\\b", "ab"},
		{"BEL", "a\x1b]52;c;aGk=\x07b", "ab"},
		{"two", "\x1b]52;c;eA==\x07a\x1b]52;c;eQ==\x1b\\b", "ab"},
		{"other OSCs stay", "\x1b]2;title\x07\x1b]52;c;eA==\x07\x1b]8;;u\x1b\\", "\x1b]2;title\x07\x1b]8;;u\x1b\\"},
		{"ended by another sequence, which stays", "a\x1b]52;c;eA==\x1b[1mb", "a\x1b[1mb"},
		{"unfinished at the end is kept", "a\x1b]52;c;eA", "a\x1b]52;c;eA"},
		{"cut between ESC and backslash is kept", "a\x1b]52;c;eA==\x1b", "a\x1b]52;c;eA==\x1b"},
		{"a finished one before an unfinished one", "\x1b]52;c;eA==\x07a\x1b]52;c;e", "a\x1b]52;c;e"},
	} {
		t.Run(c.name, func(t *testing.T) {
			if got := string(WithoutClipboard([]byte(c.in))); got != c.want {
				t.Fatalf("got %q, want %q", got, c.want)
			}
		})
	}
}
