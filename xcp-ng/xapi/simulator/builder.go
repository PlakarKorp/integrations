package simulator

import "strconv"

// Object names a XAPI object by ref and uuid.
type Object struct {
	Ref  string
	UUID string
}

// SR describes a storage repository for AddSR.
type SR struct {
	NameLabel   string
	Type        string // ext, lvm, nfs, iso, ...
	ContentType string // "user" when empty
	// Record overrides raw SR fields.
	Record map[string]any
}

// VM describes a VM for AddVM. Zero fields take the defaults of a running
// HVM guest that allows snapshots.
type VM struct {
	NameLabel string
	Disks     []Disk
	CDs       []CD
	// Record overrides raw VM fields, e.g. is_a_template, power_state,
	// allowed_operations, platform. It is applied last.
	Record map[string]any
}

// Disk is a disk drive of a VM.
type Disk struct {
	// Userdevice is the slot; the drive's index among disks then CDs when
	// empty.
	Userdevice string
	NameLabel  string
	Contents   []byte
	// Size is the virtual size, len(Contents) when zero. Bytes past
	// Contents read as zeros.
	Size int64
	// SR holds the disk; LocalSR when zero.
	SR Object
	// Record and VBDRecord override raw VDI and VBD fields.
	Record    map[string]any
	VBDRecord map[string]any
}

// CD is a CD drive of a VM, with an ISO from ISOSR in it unless Empty.
type CD struct {
	Userdevice string
	Empty      bool
}

// VMObjects names a VM added by AddVM and its drives, in the order given.
type VMObjects struct {
	Object
	Disks []Drive
	CDs   []Drive
}

// Drive is a VBD and the VDI in it; VDI is zero for an empty drive.
type Drive struct {
	VBD, VDI Object
}

// VDIRefs returns the refs of the VM's disks and ISOs.
func (v VMObjects) VDIRefs() []string {
	var out []string
	for _, d := range append(append([]Drive{}, v.Disks...), v.CDs...) {
		if d.VDI.Ref != "" {
			out = append(out, d.VDI.Ref)
		}
	}
	return out
}

// AddSR adds a storage repository.
func (s *Simulator) AddSR(sr SR) Object {
	s.t.Helper()
	fields := map[string]any{}
	if sr.NameLabel != "" {
		fields["name_label"] = sr.NameLabel
	}
	if sr.Type != "" {
		fields["type"] = sr.Type
	}
	if sr.ContentType != "" {
		fields["content_type"] = sr.ContentType
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ref := s.build("SR", fields, sr.Record)
	return s.objectOf(ref)
}

// AddVM adds a VM with its drives. Call it from the test goroutine.
func (s *Simulator) AddVM(vm VM) VMObjects {
	s.t.Helper()
	s.mu.Lock()
	defer s.mu.Unlock()

	fields := map[string]any{}
	if vm.NameLabel != "" {
		fields["name_label"] = vm.NameLabel
	}
	vmRef := s.build("VM", fields, vm.Record)
	vmObj := s.objects[vmRef]
	attached := vmObj.str("power_state") == "Running" || vmObj.str("power_state") == "Paused"
	out := VMObjects{Object: s.objectOf(vmRef)}

	slot := 0
	nextSlot := func(userdevice string) string {
		defer func() { slot++ }()
		if userdevice != "" {
			return userdevice
		}
		return strconv.Itoa(slot)
	}

	for _, d := range vm.Disks {
		size := d.Size
		if size == 0 {
			size = int64(len(d.Contents))
		}
		sr := d.SR
		if sr.Ref == "" {
			sr = s.LocalSR
		}
		vdi := map[string]any{"virtual_size": size, "physical_utilisation": size, "SR": sr.Ref}
		if d.NameLabel != "" {
			vdi["name_label"] = d.NameLabel
		}
		vdiRef := s.buildVDI(vdi, d.Record, d.Contents)
		vbd := map[string]any{
			"VM": vmRef, "VDI": vdiRef, "type": "Disk", "userdevice": nextSlot(d.Userdevice),
			"bootable": len(out.Disks) == 0, "currently_attached": attached,
		}
		vbdRef := s.buildVBD(vbd, d.VBDRecord)
		out.Disks = append(out.Disks, Drive{VBD: s.objectOf(vbdRef), VDI: s.objectOf(vdiRef)})
	}

	for _, cd := range vm.CDs {
		vbd := map[string]any{
			"VM": vmRef, "type": "CD", "mode": "RO", "userdevice": nextSlot(cd.Userdevice),
			"empty": cd.Empty, "currently_attached": attached,
		}
		var drive Drive
		if !cd.Empty {
			vdiRef := s.buildVDI(map[string]any{"name_label": "cd.iso", "SR": s.ISOSR.Ref, "read_only": true}, nil, nil)
			vbd["VDI"] = vdiRef
			drive.VDI = s.objectOf(vdiRef)
		}
		drive.VBD = s.objectOf(s.buildVBD(vbd, nil))
		out.CDs = append(out.CDs, drive)
	}
	return out
}

// build adds an object of class from its defaults, fields and overrides.
// It must be called with s.mu held, from the test goroutine.
func (s *Simulator) build(class string, fields, overrides map[string]any) string {
	s.t.Helper()
	merged, err := merge(defaults[class](), fields)
	if err == nil {
		merged, err = merge(merged, overrides)
	}
	if err != nil {
		s.t.Fatalf("xapi simulator: add %s: %v", class, err)
	}
	return s.add(class, merged)
}

// buildVDI adds a VDI and links it to its SR.
func (s *Simulator) buildVDI(fields, overrides map[string]any, contents []byte) string {
	ref := s.build("VDI", fields, overrides)
	vdi := s.objects[ref]
	if vdi.str("location") == "" {
		vdi.fields["location"] = vdi.str("uuid")
	}
	vdi.contents = append([]byte(nil), contents...)
	if sr, ok := s.objects[vdi.str("SR")]; ok {
		sr.appendRef("VDIs", ref)
	}
	return ref
}

// buildVBD adds a VBD and links it to its VM and VDI.
func (s *Simulator) buildVBD(fields, overrides map[string]any) string {
	ref := s.build("VBD", fields, overrides)
	s.link(ref)
	return ref
}

// link adds a VBD to the VBDs of its VM and VDI.
func (s *Simulator) link(vbdRef string) {
	vbd := s.objects[vbdRef]
	for _, ref := range []string{vbd.str("VM"), vbd.str("VDI")} {
		if o, ok := s.objects[ref]; ok {
			o.appendRef("VBDs", vbdRef)
		}
	}
}

func (s *Simulator) objectOf(ref string) Object {
	return Object{Ref: ref, UUID: s.objects[ref].str("uuid")}
}
