package simulator

import (
	"archive/tar"
	"bytes"
	"encoding/binary"
	"encoding/json"
	"encoding/xml"
	"io"
	"maps"
	"net"
	"net/http"
	"slices"
	"strconv"
	"time"
)

// sectorSize is what offsets and lengths of chunks must be a multiple of.
const sectorSize = 512

// HTTPInterceptor wraps a transfer handler. It may answer itself, e.g. with
// an error or a body cut short, or call next.ServeHTTP for the simulator's
// behaviour.
type HTTPInterceptor func(w http.ResponseWriter, r *http.Request, next http.Handler)

// InterceptHTTP wraps the transfer handler named name (export_raw_vdi,
// export_metadata, import_raw_vdi).
// Interceptors registered later run first. They see requests whose session
// is valid.
func (s *Simulator) InterceptHTTP(name string, ic HTTPInterceptor) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.httpInterceptors[name] = append(s.httpInterceptors[name], ic)
}

// serveTransfer records the request with the param naming its object,
// checks its session, then runs the interceptors and h.
func (s *Simulator) serveTransfer(name, param string, h http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		s.record(name, []any{q.Get(param)})

		s.mu.Lock()
		valid := s.sessions[q.Get("session_id")]
		ics := slices.Clone(s.httpInterceptors[name])
		s.mu.Unlock()
		if !valid {
			http.Error(w, "SESSION_INVALID", http.StatusUnauthorized)
			return
		}

		var handler http.Handler = h
		for _, ic := range ics {
			next := handler
			handler = http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) { ic(w, r, next) })
		}
		handler.ServeHTTP(w, r)
	}
}

// exportRawVDI streams the VDI named by uuid or ref in the vdi param: its
// contents, then zeros up to its virtual size.
func (s *Simulator) exportRawVDI(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	if format := q.Get("format"); format != "" && format != "raw" {
		http.Error(w, "unsupported format "+format, http.StatusNotFound)
		return
	}

	s.mu.Lock()
	id := q.Get("vdi")
	ref, ok := s.uuids[id]
	if !ok {
		ref = id
	}
	vdi, err := s.get("VDI", ref)
	var contents []byte
	var size int64
	if err == nil {
		contents, size = vdi.contents, vdi.int64("virtual_size")
	}
	s.mu.Unlock()
	if err != nil {
		http.Error(w, "VDI not found", http.StatusInternalServerError)
		return
	}

	body := io.LimitReader(io.MultiReader(bytes.NewReader(contents), zeros{}), size)
	// XAPI sends no Content-Length: the body ends when the connection does.
	// Flushing the headers keeps net/http from adding one.
	w.Header().Set("Content-Type", "application/octet-stream")
	w.WriteHeader(http.StatusOK)
	http.NewResponseController(w).Flush() //nolint:errcheck // best effort
	_, _ = io.Copy(w, body)
}

// importRawVDI writes the body to the VDI. As XAPI does, it answers 200
// before reading the body, and tells how it went through the task named by
// task_id only.
func (s *Simulator) importRawVDI(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	task := q.Get("task_id")
	w.Header().Set("Connection", "close")

	s.mu.Lock()
	id := q.Get("vdi")
	ref, ok := s.uuids[id]
	if !ok {
		ref = id
	}
	vdi, err := s.get("VDI", ref)
	var size int64
	var redirect string
	if err == nil {
		size = vdi.int64("virtual_size")
		redirect = s.redirectFor(r, vdi.str("SR"))
	}
	s.mu.Unlock()

	switch {
	case err != nil:
		s.finishTask(task, "RBAC_PERMISSION_DENIED", "http/put_import_raw_vdi", err.Error())
		http.Error(w, "HTTP 500 internal server error", http.StatusInternalServerError)
		return
	case redirect != "":
		http.Redirect(w, r, redirect, http.StatusFound)
		return
	case len(r.TransferEncoding) > 0:
		s.finishTask(task, "INTERNAL_ERROR", "Cannot handle encoding: "+r.TransferEncoding[0])
		w.WriteHeader(http.StatusNotFound)
		return
	}

	if q.Has("chunked") {
		s.importChunks(w, ref, vdi, size, task)
		return
	}

	rc := http.NewResponseController(w)
	_ = rc.EnableFullDuplex() // to read the body after answering
	w.Header().Set("Content-Type", "application/octet-stream")
	w.WriteHeader(http.StatusOK)
	_ = rc.Flush()

	contents, err := io.ReadAll(io.LimitReader(r.Body, size+1))
	if err != nil || int64(len(contents)) > size {
		s.finishTask(task, "VDI_IO_ERROR", "Device I/O errors")
		return
	}
	s.finishImport(task, ref, vdi, contents, int64(len(contents)))
}

// importChunks writes a body of chunks to the VDI: offset uint64 and length
// uint32, little endian, then the data, until a header of zeros. What no chunk
// covers is left as it is. XAPI reads the connection until that last header,
// whatever the request says about its length, so this does too.
func (s *Simulator) importChunks(w http.ResponseWriter, ref string, vdi *object, size int64, task string) {
	conn, rw, err := http.NewResponseController(w).Hijack()
	if err != nil {
		s.finishTask(task, "INTERNAL_ERROR", err.Error())
		return
	}
	defer func() { _ = conn.Close() }()
	_, _ = io.WriteString(conn, "HTTP/1.1 200 OK\r\nConnection: close\r\nContent-Type: application/octet-stream\r\n\r\n")

	s.mu.Lock()
	contents := slices.Clone(vdi.contents)
	s.mu.Unlock()
	var written int64
	for {
		var header struct {
			Offset uint64
			Length uint32
		}
		if err := binary.Read(rw, binary.LittleEndian, &header); err != nil {
			break
		}
		if header.Offset == 0 && header.Length == 0 {
			s.finishImport(task, ref, vdi, contents, written)
			return
		}
		end := header.Offset + uint64(header.Length)
		if header.Offset%sectorSize != 0 || header.Length%sectorSize != 0 || end > uint64(size) {
			break
		}
		if grow := int(end) - len(contents); grow > 0 {
			contents = append(contents, make([]byte, grow)...)
		}
		if _, err := io.ReadFull(rw, contents[header.Offset:end]); err != nil {
			break
		}
		written += int64(header.Length)
	}
	s.finishTask(task, "VDI_IO_ERROR", "Device I/O errors")
}

// finishImport sets what the VDI holds and the space it takes, unless it is
// gone by now.
func (s *Simulator) finishImport(task, ref string, vdi *object, contents []byte, used int64) {
	s.mu.Lock()
	exists := s.objects[ref] == vdi
	if exists {
		vdi.contents = contents
		vdi.fields["physical_utilisation"] = json.Number(strconv.FormatInt(used, 10))
	}
	s.mu.Unlock()
	if !exists {
		s.finishTask(task, "VDI_IO_ERROR", "Device I/O errors")
		return
	}
	s.finishTask(task)
}

// redirectFor returns where to send r when the host it was sent to cannot
// use the SR, "" when it can. s.mu must be held.
func (s *Simulator) redirectFor(r *http.Request, srRef string) string {
	hostname, port, _ := net.SplitHostPort(r.Host)
	var address string
	for _, ref := range s.objects[srRef].refs("PBDs") {
		pbd := s.objects[ref]
		if !pbd.bool("currently_attached") {
			continue
		}
		address = s.objects[pbd.str("host")].str("address")
		if address == hostname {
			return ""
		}
	}
	u := *r.URL
	u.Scheme, u.Host = "http", net.JoinHostPort(address, port)
	return u.String()
}

// finishTask marks the task failed with desc, or successful without one. A
// task that is gone or cancelled is ignored.
func (s *Simulator) finishTask(ref string, desc ...string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	task, err := s.get("task", ref)
	if err != nil || task.str("status") != "pending" {
		return
	}
	task.fields["status"] = "success"
	if len(desc) > 0 {
		task.fields["status"] = "failure"
		task.setRefs("error_info", desc)
	}
	task.fields["progress"] = json.Number("1")
	task.fields["finished"] = xapiTime(time.Now())
}

// exportMetadata answers a metadata-only XVA of the VM named by uuid: a tar
// holding ova.xml with the records of the VM, its snapshots unless
// export_snapshots=false, their VBDs and the VDIs and SRs behind them.
// Unlike XAPI, objects keep their refs as ids and VIFs are left out.
func (s *Simulator) exportMetadata(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	withSnapshots := true
	if v := q.Get("export_snapshots"); v != "" {
		b, err := strconv.ParseBool(v)
		if err != nil {
			http.Error(w, "bad export_snapshots "+v, http.StatusBadRequest)
			return
		}
		withSnapshots = b
	}

	s.mu.Lock()
	ova, err := s.ovaXML(q.Get("uuid"), withSnapshots)
	s.mu.Unlock()
	if err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "application/octet-stream")
	tw := tar.NewWriter(w)
	_ = tw.WriteHeader(&tar.Header{Name: "ova.xml", Mode: 0o644, Size: int64(len(ova))})
	_, _ = tw.Write(ova)
	_ = tw.Close()
}

// ovaXML encodes the export of the VM as XML-RPC, as XAPI writes ova.xml.
// s.mu must be held.
func (s *Simulator) ovaXML(vmUUID string, withSnapshots bool) ([]byte, error) {
	vmRef, err := s.byUUID("VM", vmUUID)
	if err != nil {
		return nil, err
	}
	vms := []string{vmRef}
	if withSnapshots {
		vms = append(vms, s.objects[vmRef].refs("snapshots")...)
	}

	var refs []string
	seen := map[string]bool{}
	add := func(ref string) {
		if _, ok := s.objects[ref]; ok && !seen[ref] {
			seen[ref] = true
			refs = append(refs, ref)
		}
	}
	for _, vm := range vms {
		add(vm)
		for _, vbd := range s.objects[vm].refs("VBDs") {
			add(vbd)
			if vdi, ok := s.objects[s.objects[vbd].str("VDI")]; ok {
				add(s.objects[vbd].str("VDI"))
				add(vdi.str("SR"))
			}
		}
	}

	objects := make([]any, 0, len(refs))
	for _, ref := range refs {
		o := s.objects[ref]
		fields := o.record()
		if !withSnapshots && o.class == "VM" {
			fields["snapshots"] = []any{}
		}
		objects = append(objects, map[string]any{"class": o.class, "id": ref, "snapshot": fields})
	}
	export := map[string]any{
		"version": map[string]any{"export_vsn": "2", "product_brand": "XCP-ng", "product_version": "8.3.0"},
		"objects": objects,
	}

	var buf bytes.Buffer
	writeXMLRPC(&buf, export)
	return buf.Bytes(), nil
}

// writeXMLRPC encodes v as an XML-RPC value. Numbers go as strings, as XAPI
// sends int64 fields.
func writeXMLRPC(buf *bytes.Buffer, v any) {
	buf.WriteString("<value>")
	switch v := v.(type) {
	case bool:
		if v {
			buf.WriteString("<boolean>1</boolean>")
		} else {
			buf.WriteString("<boolean>0</boolean>")
		}
	case string:
		_ = xml.EscapeText(buf, []byte(v))
	case json.Number:
		buf.WriteString(v.String())
	case []any:
		buf.WriteString("<array><data>")
		for _, e := range v {
			writeXMLRPC(buf, e)
		}
		buf.WriteString("</data></array>")
	case map[string]any:
		buf.WriteString("<struct>")
		for _, k := range slices.Sorted(maps.Keys(v)) {
			buf.WriteString("<member><name>")
			_ = xml.EscapeText(buf, []byte(k))
			buf.WriteString("</name>")
			writeXMLRPC(buf, v[k])
			buf.WriteString("</member>")
		}
		buf.WriteString("</struct>")
	}
	buf.WriteString("</value>")
}

type zeros struct{}

func (zeros) Read(p []byte) (int, error) {
	clear(p)
	return len(p), nil
}
