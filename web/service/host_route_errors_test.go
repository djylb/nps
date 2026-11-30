package service

import (
	"strings"
	"testing"

	"github.com/djylb/nps/lib/model"
)

func TestHostRouteErrorsReadable(t *testing.T) {
	s := DefaultIndexService{}
	for loc, want := range map[string]string{
		"~ (a": "invalid regular expression",
		"api":  "must start with /",
		"/x":   "only a regular expression location",
	} {
		_, err := s.AddHost(HostInput{Host: &model.Host{Host: "a.com", Location: loc, Priority: 1}})
		if loc != "/x" {
			_, err = s.AddHost(HostInput{Host: &model.Host{Host: "a.com", Location: loc}})
		}
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%q: %v, want %q", loc, err, want)
		}
	}
	_, err := s.EditHost(HostInput{Host: &model.Host{Host: "a.com", Location: "~ ^/(a)", PathTemplate: "/$3"}})
	if err == nil || !strings.Contains(err.Error(), "$3 refers to a missing group") {
		t.Errorf("edit: %v", err)
	}
}
