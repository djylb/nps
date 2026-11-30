package config

import "testing"

func TestHostLocationConf(t *testing.T) {
	h, err := dealHost("host=a.example\nlocation = ~ ^/api/(.*)$\npath_rewrite = /v2/$1\npriority = 5\nsubtree = true")
	if err != nil {
		t.Fatal(err)
	}
	if h.Location != "~ ^/api/(.*)$" || h.PathTemplate != "/v2/$1" || h.Priority != 5 || h.Subtree {
		t.Fatalf("got %q %q %d %v", h.Location, h.PathTemplate, h.Priority, h.Subtree)
	}
	if h, _ := dealHost("host=a.example\nlocation= = /x"); h.Location != "= /x" {
		t.Fatalf("exact: %q", h.Location)
	}
}
