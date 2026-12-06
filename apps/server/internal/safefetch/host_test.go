package safefetch

import (
	"net/url"
	"testing"
)

// Expected values are what `new URL("http://" + host).host` gives in Node.
func TestParseHost(t *testing.T) {
	for _, tc := range []struct{ in, want string }{
		{"example.com", "example.com"},
		{"EXAMPLE.Com", "example.com"},
		{"example.com.", "example.com."},
		{"%6c%6fcalhost", "localhost"},
		{"0x7f.1", "127.0.0.1"},
		{"0X7F.0.0.1", "127.0.0.1"},
		{"2130706433", "127.0.0.1"},
		{"0177.0.0.1", "127.0.0.1"},
		{"127.1", "127.0.0.1"},
		{"10.0.258", "10.0.1.2"},
		{"1.2.3.4.", "1.2.3.4"},
		{"0x", "0.0.0.0"},
		{"0", "0.0.0.0"},
		{"4294967295", "255.255.255.255"},
		{"1.2.3.foo", "1.2.3.foo"},
		{"münchen.de", "xn--mnchen-3ya.de"},
		{"MÜNCHEN.DE", "xn--mnchen-3ya.de"},
		{"bücher.example", "xn--bcher-kva.example"},
		{"例え.テスト", "xn--r8jz45g.xn--zckzah"},
		{"例え。テスト", "xn--r8jz45g.xn--zckzah"},
		{"m%C3%BCnchen.de", "xn--mnchen-3ya.de"},
		{"[::1]", "[::1]"},
		{"[0:0:0:0:0:0:0:1]", "[::1]"},
		{"[::]", "[::]"},
		{"[0:0:0:0:0:ffff:7f00:1]", "[::ffff:7f00:1]"},
		{"[::ffff:1.2.3.4]", "[::ffff:102:304]"},
		{"[1:0:0:2:0:0:0:3]", "[1:0:0:2::3]"},
		{"[1:0:0:2:0:0:3:4]", "[1::2:0:0:3:4]"},
		{"[1:2:3:4:5:6:7:0]", "[1:2:3:4:5:6:7:0]"},
		{"[2001:DB8::A]", "[2001:db8::a]"},
	} {
		got, err := ParseHost(tc.in)
		if err != nil || got != tc.want {
			t.Errorf("ParseHost(%q) = %q, %v; want %q", tc.in, got, err, tc.want)
		}
	}
}

func TestParseHostInvalid(t *testing.T) {
	for _, in := range []string{
		"",
		"a b",
		"a%20b",
		"a%zzb",
		"a<b",
		"a^b",
		"a|b",
		"a\x00b",
		"%ff",
		"1.2.3.256",
		"256.0.0.1",
		"4294967296",
		"1.2.3.4.5",
		"1.2.3.09",
		"foo.09",
		"foo.0x",
		"0xg.1",
		"[::1",
		"[1.2.3.4]",
		"[fe80::1%25eth0]",
		"[::1.02.3.4]",
		"[1:2:3:4:5:6:7:8:9]",
	} {
		if got, err := ParseHost(in); err == nil {
			t.Errorf("ParseHost(%q) = %q, want an error", in, got)
		}
	}
}

// href is the WHATWG serialisation of what parseURL and resolveReference
// return (Go leaves an empty http path empty).
func href(u *url.URL) string {
	if !isHTTP(u.Scheme) {
		return u.String()
	}
	s := u.Scheme + "://"
	if u.User != nil {
		s += u.User.String() + "@"
	}
	s += u.Host
	if u.Path == "" {
		s += "/"
	}
	s += u.Path
	if u.RawQuery != "" {
		s += "?" + u.RawQuery
	}
	if u.Fragment != "" {
		s += "#" + u.Fragment
	}
	return s
}

// Expected values are `new URL(input).href` in Node.
func TestParseURLSpecialAuthority(t *testing.T) {
	for in, want := range map[string]string{
		"http:example.com":                    "http://example.com/",
		"http:/example.com/a":                 "http://example.com/a",
		`http:\\example.com\a\b?c\d#e\f`:      `http://example.com/a/b?c\d#e\f`,
		"https:////example.com:8080":          "https://example.com:8080/",
		"HTTP:Example.com":                    "http://example.com/",
		" http:\texample.com/x\n":             "http://example.com/x",
		`http://u:p@example.com\x`:            "http://u:p@example.com/x",
		"http://EXAMPLE.com:80/a?b#c":         "http://example.com/a?b#c",
		"https://example.com:443":             "https://example.com/",
		"https://example.com:80":              "https://example.com:80/",
		"javascript:alert(1)":                 "javascript:alert(1)",
		"mailto:someone@example.com":          "mailto:someone@example.com",
		"http://[0:0:0:0:0:ffff:7f00:1]:8080": "http://[::ffff:7f00:1]:8080/",
	} {
		u, err := parseURL(in)
		if err != nil || href(u) != want {
			t.Errorf("parseURL(%q) = %v, %v; want %q", in, u, err, want)
		}
	}
	for _, in := range []string{"http:///", "http:", `https:\\`, "http://?x"} {
		if u, err := parseURL(in); err == nil {
			t.Errorf("parseURL(%q) = %v, want an error", in, u)
		}
	}
}

// Expected values are `new URL(ref, "http://a.test/b/c").href` in Node.
func TestResolveReference(t *testing.T) {
	base, _ := url.Parse("http://a.test/b/c")
	for ref, want := range map[string]string{
		"d":                   "http://a.test/b/d",
		"/d":                  "http://a.test/d",
		`\d`:                  "http://a.test/d",
		"//x.test/d":          "http://x.test/d",
		`\\x.test\d`:          "http://x.test/d",
		"///x.test/d":         "http://x.test/d",
		`/\x.test/d`:          "http://x.test/d",
		"http:d":              "http://a.test/b/d",
		"http:/d":             "http://a.test/d",
		`http:\\x.test`:       "http://x.test/",
		"http://x.test":       "http://x.test/",
		"https:x.test/d":      "https://x.test/d",
		`HTTPS:\\x.test`:      "https://x.test/",
		"?q":                  "http://a.test/b/c?q",
		"#f":                  "http://a.test/b/c#f",
		"../d":                "http://a.test/d",
		"ftp://x.test/":       "ftp://x.test/",
		"javascript:alert(1)": "javascript:alert(1)",
		`d\e?x\y`:             `http://a.test/b/d/e?x\y`,
	} {
		u, err := resolveReference(base, ref)
		if err != nil || href(u) != want {
			t.Errorf("resolveReference(%q) = %v, %v; want %q", ref, u, err, want)
		}
	}
}
