package remote

import (
	"io"
	"strings"
	"testing"
)

func TestOutputSplitsProgressFromResult(t *testing.T) {
	var got []string
	o := &Output{Log: func(s string) { got = append(got, s) }}
	for _, chunk := range []string{"MCM_LOG \"one\"\nMCM_L", "OG \"\\u0e44\"\n{\"ok\"", ":true}\n"} {
		if _, e := o.Write([]byte(chunk)); e != nil {
			t.Fatal(e)
		}
	}
	r, e := o.Result()
	if e != nil || strings.Join(got, "|") != "one|ไ" || string(r) != `{"ok":true}` {
		t.Fatalf("%q %s %v", got, r, e)
	}
	o = &Output{}
	o.Write([]byte(`{"error":"stop the server first"}`))
	if _, e := o.Result(); e == nil || e.Error() != "stop the server first" {
		t.Fatal(e)
	}
}

func TestOutputBudget(t *testing.T) {
	o := &Output{}
	big := strings.NewReader(strings.Repeat("x", MaxResult+1))
	if _, err := io.Copy(o, big); err == nil {
		t.Fatal("result exceeded its budget")
	}
}
