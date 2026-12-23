package procutil

import (
	"reflect"
	"testing"
)

func TestWithoutEnv(t *testing.T) {
	env := []string{"PATH=/bin", "MODEL_KEY=secret=with=equals", "MODEL_KEY_OLD=kept", "EMPTY="}
	if got, want := WithoutEnv(env, []string{"MODEL_KEY", "NOT_SET"}), []string{"PATH=/bin", "MODEL_KEY_OLD=kept", "EMPTY="}; !reflect.DeepEqual(got, want) {
		t.Errorf("got %q, want %q", got, want)
	}
	if got := WithoutEnv(env, nil); !reflect.DeepEqual(got, env) {
		t.Errorf("with nothing to hide got %q", got)
	}
}
