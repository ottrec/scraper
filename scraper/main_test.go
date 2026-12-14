package main

import (
	"net/url"
	"strings"
	"testing"
)

func TestMatchDomain(t *testing.T) {
	for _, tc := range [][]string{
		{".example.com",
			"example.com",
			"test.example.com",
			"EXAMPLE.com",
			"Test.Example.Com",
			"example.com.",
			"test.example.com.",
			"-",
			"-test.com",
			"-example.com.test",
			"-test.example.com.test"},
		{"example.com",
			"example.com",
			"EXAMPLE.com",
			"example.com.",
			"-",
			"-test.example.com",
			"-Test.Example.Com",
			"-test.example.com.",
			"-test.com",
			"-example.com.test",
			"-test.example.com.test"},
		{"",
			"example.com",
			"EXAMPLE.com",
			"example.com.",
			"",
			"test.example.com",
			"Test.Example.Com",
			"test.example.com.",
			"test.com",
			"example.com.test",
			"test.example.com.test"},
	} {
		for _, s := range tc {
			s, not := strings.CutPrefix(s, "-")
			if matchDomain(tc[0], &url.URL{Host: s}) != !not {
				t.Errorf("match(%q, %q) != %t", tc[0], s, !not)
			}
		}
	}
}
