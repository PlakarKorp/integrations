package simulator

import (
	"bytes"
	"crypto/rand"
	"encoding/json"
	"fmt"
	"maps"
	"slices"
	"time"
)

// object is one XAPI object. Fields hold what get_record answers, in their
// decoded JSON form: string, bool, json.Number, []any, map[string]any.
type object struct {
	class  string
	fields map[string]any
	// contents of a VDI, shared between a disk and its snapshots: replace
	// it, never write to it.
	contents []byte
}

// add stores a new object of class and returns its ref. fields must be
// normalized; a uuid is generated when fields has none.
func (s *Simulator) add(class string, fields map[string]any) string {
	ref := "OpaqueRef:" + newUUID()
	if id, _ := fields["uuid"].(string); id == "" {
		fields["uuid"] = newUUID()
	}
	s.objects[ref] = &object{class: class, fields: fields}
	s.uuids[fields["uuid"].(string)] = ref
	return ref
}

func (s *Simulator) remove(ref string) {
	o, ok := s.objects[ref]
	if !ok {
		return
	}
	delete(s.uuids, o.str("uuid"))
	delete(s.objects, ref)
}

// get returns the live object of class behind ref.
func (s *Simulator) get(class, ref string) (*object, error) {
	o, ok := s.objects[ref]
	if !ok || o.class != class {
		return nil, Error{"HANDLE_INVALID", class, ref}
	}
	return o, nil
}

func (s *Simulator) byUUID(class, uuid string) (string, error) {
	ref, ok := s.uuids[uuid]
	if !ok || s.objects[ref].class != class {
		return "", Error{"UUID_INVALID", class, uuid}
	}
	return ref, nil
}

func (o *object) record() map[string]any {
	return deepCopy(o.fields).(map[string]any)
}

func (o *object) str(field string) string {
	v, _ := o.fields[field].(string)
	return v
}

func (o *object) int64(field string) int64 {
	n, _ := o.fields[field].(json.Number)
	v, _ := n.Int64()
	return v
}

func (o *object) bool(field string) bool {
	v, _ := o.fields[field].(bool)
	return v
}

func (o *object) refs(field string) []string {
	list, _ := o.fields[field].([]any)
	out := make([]string, 0, len(list))
	for _, v := range list {
		if ref, ok := v.(string); ok {
			out = append(out, ref)
		}
	}
	return out
}

func (o *object) setRefs(field string, refs []string) {
	list := make([]any, len(refs))
	for i, ref := range refs {
		list[i] = ref
	}
	o.fields[field] = list
}

func (o *object) appendRef(field, ref string) {
	o.setRefs(field, append(o.refs(field), ref))
}

func (o *object) removeRef(field, ref string) {
	o.setRefs(field, slices.DeleteFunc(o.refs(field), func(r string) bool { return r == ref }))
}

// normalize brings values to their decoded JSON form, so that []string and
// []any, or int and json.Number, read the same.
func normalize(fields map[string]any) (map[string]any, error) {
	b, err := json.Marshal(fields)
	if err != nil {
		return nil, err
	}
	dec := json.NewDecoder(bytes.NewReader(b))
	dec.UseNumber()
	var out map[string]any
	if err := dec.Decode(&out); err != nil {
		return nil, err
	}
	if out == nil {
		out = map[string]any{}
	}
	return out, nil
}

// merge normalizes defaults overlaid with overrides, field by field.
func merge(defaults, overrides map[string]any) (map[string]any, error) {
	fields := maps.Clone(defaults)
	maps.Copy(fields, overrides)
	return normalize(fields)
}

func deepCopy(v any) any {
	switch v := v.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, e := range v {
			out[k] = deepCopy(e)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, e := range v {
			out[i] = deepCopy(e)
		}
		return out
	default:
		return v
	}
}

func newUUID() string {
	var b [16]byte
	_, _ = rand.Read(b[:]) // never fails
	b[6] = b[6]&0x0f | 0x40
	b[8] = b[8]&0x3f | 0x80
	return fmt.Sprintf("%x-%x-%x-%x-%x", b[0:4], b[4:6], b[6:8], b[8:10], b[10:])
}

// xapiTime formats t as XAPI datetimes are sent over JSON-RPC.
func xapiTime(t time.Time) string {
	return t.UTC().Format("20060102T15:04:05Z")
}

var epoch = xapiTime(time.Unix(0, 0))
