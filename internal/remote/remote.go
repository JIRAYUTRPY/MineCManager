// Package remote holds the fixed control program run on Fleet VMs (remote.py) and the parsing of
// its output. The SSH runner and the VM agent run the same program the same way: one stdin
// frame "MCM_INPUT_V1\n" + JSON, "MCM_LOG <json string>" progress lines, then one JSON result.
package remote

import (
	"bytes"
	_ "embed"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
)

//go:embed remote.py
var Script string

// Command is the python3 invocation that runs Script; user data never enters it.
func Command() string {
	return "python3 -c \"import base64;exec(base64.b64decode('" + base64.StdEncoding.EncodeToString([]byte(Script)) + "'))\""
}

// Args runs Script without a shell (for exec.Command).
func Args() []string {
	return []string{"python3", "-c", "import base64;exec(base64.b64decode('" + base64.StdEncoding.EncodeToString([]byte(Script)) + "'))"}
}

// Frame is the stdin the program expects for one input.
func Frame(input map[string]any) ([]byte, error) {
	b, err := json.Marshal(input)
	if err != nil {
		return nil, err
	}
	return append([]byte("MCM_INPUT_V1\n"), b...), nil
}

// MaxResult bounds the JSON result (progress lines are streamed, not kept).
const MaxResult = 4 << 20

var ErrTooLarge = errors.New("remote output exceeds limit")

// Output is the program's stdout: MCM_LOG lines go to Log, the rest is the bounded result.
type Output struct {
	Log func(string)
	out bytes.Buffer
	buf []byte
}

func (o *Output) keep(p []byte) error {
	if o.out.Len()+len(p) > MaxResult {
		return ErrTooLarge
	}
	o.out.Write(p)
	return nil
}

func (o *Output) Write(p []byte) (int, error) {
	o.buf = append(o.buf, p...)
	for {
		i := bytes.IndexByte(o.buf, '\n')
		if i < 0 {
			break
		}
		if text, ok := bytes.CutPrefix(o.buf[:i], []byte("MCM_LOG ")); ok {
			var line string
			if json.Unmarshal(text, &line) == nil && o.Log != nil {
				o.Log(line)
			}
		} else if e := o.keep(o.buf[:i+1]); e != nil {
			return 0, e
		}
		o.buf = o.buf[i+1:]
	}
	if len(o.buf) > MaxResult {
		return 0, ErrTooLarge
	}
	return len(p), nil
}

// Result flushes the last partial line and returns the program's JSON result, or its
// {"error": ...} message as an error.
func (o *Output) Result() (json.RawMessage, error) {
	if e := o.keep(o.buf); e != nil {
		return nil, e
	}
	o.buf = nil
	result := bytes.TrimSpace(o.out.Bytes())
	if !json.Valid(result) {
		return nil, errors.New("invalid remote response")
	}
	var envelope struct {
		Error string `json:"error"`
	}
	_ = json.Unmarshal(result, &envelope)
	if envelope.Error != "" {
		return nil, errors.New(strings.TrimSpace(envelope.Error))
	}
	return append(json.RawMessage(nil), result...), nil
}
