package lower

import (
	"testing"

	"github.com/sstriker/buildstream-bazel/internal/shadow"
)

func TestClassify_VersionQuery(t *testing.T) {
	for name, tc := range map[string]struct {
		call shadow.ExecuteProcessCall
		want Bucket
	}{
		// SDL's cmake/sdlchecks.cmake.
		"exit status": {
			call: shadow.ExecuteProcessCall{
				Commands:       [][]string{{"/usr/bin/wayland-scanner", "--version"}},
				ResultVariable: "WAYLAND_SCANNER_VERSION_RC",
			},
			want: BucketProbe,
		},
		// The answer ends up in a file, which a target may use.
		"output file": {
			call: shadow.ExecuteProcessCall{
				Commands:   [][]string{{"/usr/bin/wayland-scanner", "--version"}},
				OutputFile: "version.txt",
			},
			want: BucketFileProducing,
		},
		// Anything else that the tool does is not known to be a query.
		"other arguments": {
			call: shadow.ExecuteProcessCall{
				Commands:       [][]string{{"/usr/bin/wayland-scanner", "--version", "client-header", "a.xml", "a.h"}},
				ResultVariable: "RC",
			},
			want: BucketRefuse,
		},
	} {
		t.Run(name, func(t *testing.T) {
			if got := Classify(tc.call); got.Bucket != tc.want {
				t.Errorf("Classify() = %+v, want bucket %q", got, tc.want)
			}
		})
	}
}
