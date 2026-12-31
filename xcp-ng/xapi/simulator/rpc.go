package simulator

import (
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
)

// Error is a XAPI error description, ["CODE", "param", ...]. Return it
// from an interceptor to answer with that error.
type Error []string

func (e Error) Error() string { return strings.Join(e, " ") }

// Handler answers a call. Params leave out the session ref.
type Handler func(params []any) (any, error)

// Interceptor wraps a method. It may answer itself or call next for the
// simulator's behaviour, before or after acting on the pool.
type Interceptor func(params []any, next Handler) (any, error)

// Intercept wraps method with ic. Interceptors registered later run first.
// They see calls whose session is valid, and run without the simulator's
// lock, so they may call its methods. A method the simulator does not
// implement may be intercepted too; next then fails with
// MESSAGE_METHOD_UNKNOWN.
func (s *Simulator) Intercept(method string, ic Interceptor) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.interceptors[method] = append(s.interceptors[method], ic)
}

// Always makes Fail fail every call.
const Always = -1

// Fail makes the next times calls to method fail with desc, ["CODE",
// "param", ...], and lets later calls through.
func (s *Simulator) Fail(method string, times int, desc ...string) {
	var mu sync.Mutex
	remaining := times
	s.Intercept(method, func(params []any, next Handler) (any, error) {
		mu.Lock()
		fail := remaining != 0
		if remaining > 0 {
			remaining--
		}
		mu.Unlock()
		if fail {
			return nil, Error(desc)
		}
		return next(params)
	})
}

// method is a XAPI method the simulator implements. fn runs with s.mu held.
type method struct {
	// arity counts params after the session ref; optional ones may follow.
	arity, optional int
	// sessionless methods take no session ref.
	sessionless bool
	fn          func(s *Simulator, session string, params []any) (any, error)
}

var methods = map[string]method{
	"session.login_with_password": {arity: 2, optional: 2, sessionless: true, fn: (*Simulator).login},
	"session.logout":              {arity: 0, fn: (*Simulator).logout},
	"VM.snapshot":                 {arity: 2, fn: (*Simulator).vmSnapshot},
	"VM.destroy":                  {arity: 1, fn: (*Simulator).vmDestroy},
	"VM.create":                   {arity: 1, fn: (*Simulator).vmCreate},
	"VM.start":                    {arity: 3, fn: (*Simulator).vmStart},
	"VM.clean_shutdown":           {arity: 1, fn: vmShutdown("clean_shutdown")},
	"VM.hard_shutdown":            {arity: 1, fn: vmShutdown("hard_shutdown")},
	"VM.set_bios_strings":         {arity: 2, fn: (*Simulator).vmSetBIOSStrings},
	"VBD.create":                  {arity: 1, fn: (*Simulator).vbdCreate},
	"VBD.destroy":                 {arity: 1, fn: (*Simulator).vbdDestroy},
	"VIF.create":                  {arity: 1, fn: (*Simulator).vifCreate},
	"network.get_by_name_label":   {arity: 1, fn: (*Simulator).networkGetByNameLabel},
	"VDI.create":                  {arity: 1, fn: (*Simulator).vdiCreate},
	"VDI.destroy":                 {arity: 1, fn: (*Simulator).vdiDestroy},
	"task.create":                 {arity: 2, fn: (*Simulator).taskCreate},
	"task.cancel":                 {arity: 1, fn: (*Simulator).taskCancel},
	"task.destroy":                {arity: 1, fn: (*Simulator).taskDestroy},
}

// lookup finds the method by name, the generic accessors of every class
// included.
func lookup(name string) (method, bool) {
	if m, ok := methods[name]; ok {
		return m, true
	}
	class, op, ok := strings.Cut(name, ".")
	if !ok || defaults[class] == nil {
		return method{}, false
	}
	switch op {
	case "get_record":
		return method{arity: 1, fn: getRecord(class)}, true
	case "get_by_uuid":
		return method{arity: 1, fn: getByUUID(class)}, true
	case "get_all":
		return method{arity: 0, fn: getAll(class)}, true
	case "get_all_records":
		return method{arity: 0, fn: getAllRecords(class)}, true
	}
	if field, ok := strings.CutPrefix(op, "add_to_"); ok && isMap(class, field) {
		return method{arity: 3, fn: addToMap(class, field)}, true
	}
	if field, ok := strings.CutPrefix(op, "remove_from_"); ok && isMap(class, field) {
		return method{arity: 2, fn: removeFromMap(class, field)}, true
	}
	if field, ok := strings.CutPrefix(op, "get_"); ok {
		if _, known := defaults[class]()[field]; known {
			return method{arity: 1, fn: getField(class, field)}, true
		}
	}
	return method{}, false
}

func isMap(class, field string) bool {
	_, ok := defaults[class]()[field].(map[string]any)
	return ok
}

func (s *Simulator) serveRPC(w http.ResponseWriter, r *http.Request) {
	var req struct {
		Method string          `json:"method"`
		Params []any           `json:"params"`
		ID     json.RawMessage `json:"id"`
	}
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 16<<20)).Decode(&req); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}

	result, err := s.call(req.Method, req.Params)
	resp := map[string]any{"jsonrpc": "2.0", "id": req.ID}
	if err != nil {
		resp["error"] = rpcError(err)
	} else {
		resp["result"] = result
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(resp)
}

// call checks the method, its params and the session, then runs the
// interceptors and the method.
func (s *Simulator) call(name string, params []any) (any, error) {
	if name, ok := strings.CutPrefix(name, "Async."); ok {
		return s.callAsync(name, params)
	}
	m, known := lookup(name)

	var session string
	args := params
	if !m.sessionless && len(params) > 0 {
		session, _ = params[0].(string)
		args = params[1:]
	}
	if m.sessionless {
		s.record(name, nil)
	} else {
		s.record(name, slices.Clone(args))
	}

	s.mu.Lock()
	ics := slices.Clone(s.interceptors[name])
	s.mu.Unlock()
	if !known && len(ics) == 0 {
		return nil, Error{"MESSAGE_METHOD_UNKNOWN", name}
	}
	if known && (len(args) < m.arity || len(args) > m.arity+m.optional) {
		// XAPI counts params without the session ref, and a missing session
		// ref as -1.
		got := len(params)
		if !m.sessionless {
			got--
		}
		return nil, Error{"MESSAGE_PARAMETER_COUNT_MISMATCH", name, strconv.Itoa(m.arity), strconv.Itoa(got)}
	}
	if !m.sessionless {
		s.mu.Lock()
		valid := s.sessions[session]
		s.mu.Unlock()
		if !valid {
			return nil, Error{"SESSION_INVALID", session}
		}
	}

	h := func(args []any) (any, error) {
		if !known {
			return nil, Error{"MESSAGE_METHOD_UNKNOWN", name}
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		return m.fn(s, session, args)
	}
	for _, ic := range ics {
		next := h
		h = func(args []any) (any, error) { return ic(args, next) }
	}
	return h(args)
}

// callAsync runs the method in the background, interceptors included, and
// returns the task that tells how it went.
func (s *Simulator) callAsync(name string, params []any) (any, error) {
	var session string
	if len(params) > 0 {
		session, _ = params[0].(string)
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	if !s.sessions[session] {
		return nil, Error{"SESSION_INVALID", session}
	}
	task, err := s.taskCreate(session, []any{"Async." + name, ""})
	if err != nil {
		return nil, err
	}
	go func() {
		var desc Error
		if _, err := s.call(name, params); err != nil && !errors.As(err, &desc) {
			desc = Error{"INTERNAL_ERROR", err.Error()}
		}
		s.finishTask(task.(string), desc...)
	}()
	return task, nil
}

// rpcError encodes err as XAPI does over JSON-RPC: the code in message,
// its params in data.
func rpcError(err error) map[string]any {
	var desc Error
	if !errors.As(err, &desc) || len(desc) == 0 {
		desc = Error{"INTERNAL_ERROR", err.Error()}
	}
	return map[string]any{"code": 1, "message": desc[0], "data": desc[1:]}
}

// stringParam returns params[i] as a string, refs and uuids included.
func stringParam(params []any, i int) (string, error) {
	v, ok := params[i].(string)
	if !ok {
		return "", Error{"INTERNAL_ERROR", fmt.Sprintf("Failure(\"Expected string, got '%s'\")", rpcValue(params[i]))}
	}
	return v, nil
}

// rpcValue formats a param as XAPI's OCaml rpc library prints it in errors.
func rpcValue(v any) string {
	switch v := v.(type) {
	case float64:
		if v == float64(int64(v)) {
			return fmt.Sprintf("I(%d)", int64(v))
		}
		return fmt.Sprintf("F(%g)", v)
	case bool:
		return fmt.Sprintf("B(%t)", v)
	case nil:
		return "N"
	}
	return fmt.Sprint(v)
}

func (s *Simulator) login(_ string, params []any) (any, error) {
	user, _ := params[0].(string)
	password, _ := params[1].(string)
	if user != User || password != Password {
		return nil, Error{"SESSION_AUTHENTICATION_FAILED", user, "Authentication failure"}
	}
	session := "OpaqueRef:" + newUUID()
	s.sessions[session] = true
	return session, nil
}

func (s *Simulator) logout(session string, _ []any) (any, error) {
	delete(s.sessions, session)
	return "", nil
}

func getRecord(class string) func(*Simulator, string, []any) (any, error) {
	return func(s *Simulator, _ string, params []any) (any, error) {
		ref, err := stringParam(params, 0)
		if err != nil {
			return nil, err
		}
		o, err := s.get(class, ref)
		if err != nil {
			return nil, err
		}
		return o.record(), nil
	}
}

func getField(class, field string) func(*Simulator, string, []any) (any, error) {
	return func(s *Simulator, _ string, params []any) (any, error) {
		ref, err := stringParam(params, 0)
		if err != nil {
			return nil, err
		}
		o, err := s.get(class, ref)
		if err != nil {
			return nil, err
		}
		return deepCopy(o.fields[field]), nil
	}
}

func addToMap(class, field string) func(*Simulator, string, []any) (any, error) {
	return func(s *Simulator, _ string, params []any) (any, error) {
		m, ref, key, err := s.mapParam(class, field, params)
		if err != nil {
			return nil, err
		}
		value, err := stringParam(params, 2)
		if err != nil {
			return nil, err
		}
		if _, ok := m[key]; ok {
			return nil, Error{"MAP_DUPLICATE_KEY", class, field, ref, key}
		}
		m[key] = value
		return "", nil
	}
}

// removeFromMap answers as if it had worked for a key that is not there, as
// XAPI does.
func removeFromMap(class, field string) func(*Simulator, string, []any) (any, error) {
	return func(s *Simulator, _ string, params []any) (any, error) {
		m, _, key, err := s.mapParam(class, field, params)
		if err != nil {
			return nil, err
		}
		delete(m, key)
		return "", nil
	}
}

// mapParam returns the map field of the object in params, its ref, and the
// key to change.
func (s *Simulator) mapParam(class, field string, params []any) (m map[string]any, ref, key string, err error) {
	if ref, err = stringParam(params, 0); err != nil {
		return nil, "", "", err
	}
	if key, err = stringParam(params, 1); err != nil {
		return nil, "", "", err
	}
	o, err := s.get(class, ref)
	if err != nil {
		return nil, "", "", err
	}
	m, ok := o.fields[field].(map[string]any)
	if !ok {
		m = map[string]any{}
		o.fields[field] = m
	}
	return m, ref, key, nil
}

func getByUUID(class string) func(*Simulator, string, []any) (any, error) {
	return func(s *Simulator, _ string, params []any) (any, error) {
		uuid, err := stringParam(params, 0)
		if err != nil {
			return nil, err
		}
		return s.byUUID(class, uuid)
	}
}

func getAll(class string) func(*Simulator, string, []any) (any, error) {
	return func(s *Simulator, _ string, _ []any) (any, error) {
		refs := []string{}
		for ref, o := range s.objects {
			if o.class == class {
				refs = append(refs, ref)
			}
		}
		slices.Sort(refs)
		return refs, nil
	}
}

func getAllRecords(class string) func(*Simulator, string, []any) (any, error) {
	return func(s *Simulator, _ string, _ []any) (any, error) {
		records := map[string]any{}
		for ref, o := range s.objects {
			if o.class == class {
				records[ref] = o.record()
			}
		}
		return records, nil
	}
}
