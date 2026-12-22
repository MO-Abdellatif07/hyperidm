package main

import "testing"

func TestParseCLIURLArg(t *testing.T) {
	cases := []struct {
		name string
		in   string
		want string
	}{
		{"direct_http", "http://example.com/file.zip", "http://example.com/file.zip"},
		{"direct_https", "  https://example.com/video.mp4  ", "https://example.com/video.mp4"},
		{"proto_direct_https", "hyperidm://https://example.com/archive.7z", "https://example.com/archive.7z"},
		{"proto_direct_http", "HYPERIDM://http://example.com/a.bin", "http://example.com/a.bin"},
		{"proto_query_url", "hyperidm://download?url=https%3A%2F%2Fexample.com%2Fapp.exe", "https://example.com/app.exe"},
		{"reject_file_scheme", "file:///etc/passwd", ""},
		{"reject_javascript", "javascript:alert(1)", ""},
		{"reject_proto_file", "hyperidm://file:///C:/Windows/win.ini", ""},
		{"reject_proto_query_js", "hyperidm://download?url=javascript%3Aalert(1)", ""},
		{"reject_plain", "not-a-url", ""},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := parseCLIURLArg(tc.in); got != tc.want {
				t.Fatalf("parseCLIURLArg(%q) = %q, want %q", tc.in, got, tc.want)
			}
		})
	}
}
