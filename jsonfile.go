package main

// Editing a JSON settings file without reordering or reformatting the keys that
// are not ours.

import (
	"bytes"
	"encoding/json"
	"errors"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
)

type field struct {
	key   string
	value json.RawMessage
}

type object struct {
	fields  []field
	indent  string
	newline bool
}

var firstIndent = regexp.MustCompile(`\n([ \t]+)"`)

func parseObject(data []byte) (*object, error) {
	o := &object{indent: "  ", newline: bytes.HasSuffix(data, []byte("\n"))}
	if match := firstIndent.FindSubmatch(data); match != nil {
		o.indent = string(match[1])
	}
	notObject := errors.New("is not a valid JSON object")
	if !json.Valid(data) {
		return nil, notObject
	}
	decoder := json.NewDecoder(bytes.NewReader(data))
	if token, err := decoder.Token(); err != nil || token != json.Delim('{') {
		return nil, notObject
	}
	for decoder.More() {
		key, err := decoder.Token()
		if err != nil {
			return nil, notObject
		}
		var value json.RawMessage
		if err := decoder.Decode(&value); err != nil {
			return nil, notObject
		}
		o.fields = append(o.fields, field{key.(string), value})
	}
	return o, nil
}

func (o *object) index(key string) int {
	for i := len(o.fields) - 1; i >= 0; i-- {
		if o.fields[i].key == key {
			return i
		}
	}
	return -1
}

func (o *object) get(key string) (json.RawMessage, bool) {
	if i := o.index(key); i >= 0 {
		return o.fields[i].value, true
	}
	return nil, false
}

func (o *object) set(key string, value json.RawMessage) {
	if i := o.index(key); i >= 0 {
		o.fields[i].value = value
		return
	}
	o.fields = append(o.fields, field{key, value})
}

func (o *object) remove(key string) {
	o.fields = slices.DeleteFunc(o.fields, func(f field) bool { return f.key == key })
}

func (o *object) encode() []byte {
	lines := make([]string, len(o.fields))
	for i, f := range o.fields {
		var key bytes.Buffer
		encoder := json.NewEncoder(&key)
		encoder.SetEscapeHTML(false)
		_ = encoder.Encode(f.key)
		lines[i] = o.indent + strings.TrimSpace(key.String()) + ": " + string(f.value)
	}
	text := "{}"
	if len(lines) > 0 {
		text = "{\n" + strings.Join(lines, ",\n") + "\n}"
	}
	if o.newline {
		text += "\n"
	}
	return []byte(text)
}

// writeAtomic replaces path in one step, so nobody ever reads half a file.
func writeAtomic(path string, data []byte, mode os.FileMode) error {
	temp, err := os.CreateTemp(filepath.Dir(path), ".agent-peace-*")
	if err != nil {
		return err
	}
	_, err = temp.Write(data)
	err = errors.Join(err, temp.Chmod(mode), temp.Close())
	if err == nil {
		err = os.Rename(temp.Name(), path)
	}
	if err != nil {
		_ = os.Remove(temp.Name())
	}
	return err
}

// dockerJSON adds or removes our cgroup-parent in a Docker daemon.json,
// read from in and written to out.
func dockerJSON(remove bool, in io.Reader, out, errOut io.Writer) int {
	const key, ours = "cgroup-parent", `"agent_peace_docker.slice"`
	const formerly = `"aforo-docker.slice"` // the first name of the tool
	data, err := io.ReadAll(in)
	if err != nil {
		return 1
	}
	source := data
	if len(bytes.TrimSpace(source)) == 0 {
		source = []byte("{}")
	}
	o, err := parseObject(source)
	if err != nil {
		io.WriteString(errOut, "agent-peace: daemon.json "+err.Error()+"; leaving it alone\n")
		return 1
	}
	o.newline = true
	value, has := o.get(key)
	if has && string(value) == formerly {
		o.set(key, json.RawMessage(ours))
		value = json.RawMessage(ours)
		data = o.encode()
	}
	// A result that was not written whole must not replace the file.
	write := func(result []byte) int {
		if _, err := out.Write(result); err != nil {
			io.WriteString(errOut, "agent-peace: could not write the result: "+err.Error()+"\n")
			return 1
		}
		return 0
	}
	switch {
	case has && string(value) != ours && !remove:
		io.WriteString(errOut, "agent-peace: daemon.json already has cgroup-parent "+string(value)+"; not changing it\n")
		return 3
	case remove && (!has || string(value) != ours):
		return write(data)
	case remove:
		o.remove(key)
	default:
		o.set(key, json.RawMessage(ours))
	}
	return write(o.encode())
}
