package configuration

import "testing"

func TestRevisionTag(t *testing.T) {
	for _, value := range []string{`"id:uid:3:decision"`, `"id::1:"`, `":uid:1:"`} {
		tag, ok := ParseRevision(value)
		if !ok || tag.String() != value {
			t.Errorf("cannot round-trip %q", value)
		}
	}
	for _, value := range []string{"", "id:uid:3", "id:uid:0:", "id:uid:x:", "id:uid:1:d:extra"} {
		if _, ok := ParseRevision(value); ok {
			t.Errorf("accepted %q", value)
		}
	}
}
