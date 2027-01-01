package llm

import "testing"

func TestIsLoopbackHTTP(t *testing.T) {
	cases := []struct {
		url  string
		want bool
	}{
		{"http://127.0.0.1:8080/v1", true},
		{"http://localhost:11434/v1", true},
		{"http://[::1]:8080/v1", true},
		{"http://api.example.com/v1", false},
		{"https://api.deepseek.com", false},
		{"https://127.0.0.1:8443/v1", false},
	}
	for _, tc := range cases {
		if got := isLoopbackHTTP(tc.url); got != tc.want {
			t.Fatalf("isLoopbackHTTP(%q) = %v, want %v", tc.url, got, tc.want)
		}
	}
}
