package recovery

import (
	"strings"
	"testing"
)

func TestSplitGuidedAbsoluteDestination(t *testing.T) {
	for _, test := range []struct {
		name, path, parent, leaf string
		valid                    bool
	}{
		{name: "root parent", path: "/restore"},
		{name: "nested", path: "/srv/恢复", parent: "/srv", leaf: "恢复", valid: true},
		{name: "relative", path: "srv/restore"},
		{name: "root alone", path: "/"},
		{name: "duplicate slash", path: "/srv//restore"},
		{name: "dot", path: "/srv/./restore"},
		{name: "dot dot", path: "/srv/../restore"},
		{name: "trailing slash", path: "/srv/restore/"},
		{name: "backslash", path: "/srv\\restore"},
		{name: "control", path: "/srv/restore\n"},
		{name: "invalid utf8", path: "/srv/\xff"},
		{name: "reserved workspace", path: "/srv/jobs"},
		{name: "reserved guided workspace", path: "/srv/.xirang-guided-jobs"},
		{name: "reserved workspace parent", path: "/srv/.xirang-guided-jobs/restore"},
		{name: "reserved workspace ancestor", path: "/srv/.xirang-guided-jobs/job/restore"},
		{name: "similar workspace name", path: "/srv/.xirang-guided-jobs-other/restore", parent: "/srv/.xirang-guided-jobs-other", leaf: "restore", valid: true},
		{name: "long parent component", path: "/" + strings.Repeat("a", 256) + "/restore"},
		{name: "long leaf", path: "/srv/" + strings.Repeat("a", 256)},
		{name: "long path", path: "/" + strings.Repeat("a/", 2048) + "leaf"},
	} {
		t.Run(test.name, func(t *testing.T) {
			parent, leaf, ok := splitGuidedAbsoluteDestination(test.path)
			if ok != test.valid || parent != test.parent || leaf != test.leaf {
				t.Fatalf("got parent=%q leaf=%q valid=%v", parent, leaf, ok)
			}
		})
	}
}
