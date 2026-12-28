package simulator

import (
	"crypto/sha256"
	"fmt"
	"strconv"
)

// Object names a XAPI object by ref and uuid.
type Object struct {
	Ref  string
	UUID string
}

// Host describes a host for AddHost.
type Host struct {
	// Address is "localhost" when empty. The simulator answers there too,
	// and tells its hosts apart by the address a request was sent to.
	Address string
}

// SR describes a storage repository for AddSR.
type SR struct {
	NameLabel   string
	Type        string // ext, lvm, nfs, iso, ...
	ContentType string // "user" when empty
	// Hosts can use the SR; the pool master when nil.
	Hosts []Object
	// Record overrides raw SR fields.
	Record map[string]any
}

// Network describes a network for AddNetwork.
type Network struct {
	NameLabel string
	Bridge    string
	// VLAN tags the network's PIF; untagged when zero.
	VLAN int
	// Internal networks have no PIF.
	Internal bool
	// Record overrides raw network fields.
	Record map[string]any
}

// NetworkObjects names a network added by AddNetwork and its PIF, zero for
// an internal network.
type NetworkObjects struct {
	Object
	PIF Object
}

// VM describes a VM for AddVM. Zero fields take the defaults of a running
// HVM guest that allows snapshots.
type VM struct {
	NameLabel string
	Disks     []Disk
	CDs       []CD
	VIFs      []VIF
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

// VIF is a network interface of a VM.
type VIF struct {
	// Device is the slot; the VIF's index when empty.
	Device string
	// MAC is generated when empty.
	MAC string
	// Network the VIF is on; the simulator's Network when zero.
	Network Object
	// Record overrides raw VIF fields.
	Record map[string]any
}

// VMObjects names a VM added by AddVM and its drives and VIFs, in the order
// given.
type VMObjects struct {
	Object
	Disks []Drive
	CDs   []Drive
	VIFs  []Object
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

// AddHost adds a host to the pool.
func (s *Simulator) AddHost(h Host) Object {
	s.t.Helper()
	if h.Address == "" {
		h.Address = "localhost"
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.objectOf(s.build("host", map[string]any{"address": h.Address}, nil))
}

// AddSR adds a storage repository, plugged into its hosts.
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
	hosts := sr.Hosts
	if hosts == nil {
		hosts = []Object{s.Master}
	}
	for _, host := range hosts {
		pbd := s.build("PBD", map[string]any{"host": host.Ref, "SR": ref}, nil)
		s.objects[ref].appendRef("PBDs", pbd)
		s.objects[host.Ref].appendRef("PBDs", pbd)
	}
	return s.objectOf(ref)
}

// AddNetwork adds a network, with a PIF on the pool master unless it is
// internal.
func (s *Simulator) AddNetwork(n Network) NetworkObjects {
	s.t.Helper()
	fields := map[string]any{}
	if n.NameLabel != "" {
		fields["name_label"] = n.NameLabel
	}
	if n.Bridge != "" {
		fields["bridge"] = n.Bridge
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	ref := s.build("network", fields, n.Record)
	out := NetworkObjects{Object: s.objectOf(ref)}
	if n.Internal {
		return out
	}

	pif := map[string]any{"network": ref, "MAC": randomMAC()}
	if n.VLAN != 0 {
		pif["VLAN"] = n.VLAN
		pif["physical"] = false
	}
	pifRef := s.build("PIF", pif, nil)
	s.objects[ref].appendRef("PIFs", pifRef)
	out.PIF = s.objectOf(pifRef)
	return out
}

// AddVM adds a VM with its drives and VIFs. Call it from the test goroutine.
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

	for i, v := range vm.VIFs {
		network := v.Network
		if network.Ref == "" {
			network = s.Network
		}
		vif := map[string]any{
			"VM": vmRef, "network": network.Ref, "device": v.Device, "MAC": v.MAC,
			"MAC_autogenerated": v.MAC == "", "currently_attached": attached,
		}
		if v.Device == "" {
			vif["device"] = strconv.Itoa(i)
		}
		if v.MAC == "" {
			vif["MAC"] = randomMAC()
		}
		if n, ok := s.objects[network.Ref]; ok {
			vif["MTU"] = n.fields["MTU"]
		}
		vifRef := s.build("VIF", vif, v.Record)
		s.linkVIF(vifRef)
		out.VIFs = append(out.VIFs, s.objectOf(vifRef))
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

// linkVIF adds a VIF to the VIFs of its VM and network.
func (s *Simulator) linkVIF(vifRef string) {
	vif := s.objects[vifRef]
	for _, ref := range []string{vif.str("VM"), vif.str("network")} {
		if o, ok := s.objects[ref]; ok {
			o.appendRef("VIFs", vifRef)
		}
	}
}

// randomMAC returns a locally administered unicast MAC, as XAPI generates.
func randomMAC() string {
	return seededMAC(newUUID())
}

// seededMAC returns the same MAC for the same seed, as XAPI does.
func seededMAC(seed string) string {
	b := sha256.Sum256([]byte(seed))
	b[0] = b[0]&0xfc | 0x02
	return fmt.Sprintf("%02x:%02x:%02x:%02x:%02x:%02x", b[0], b[1], b[2], b[3], b[4], b[5])
}

func (s *Simulator) objectOf(ref string) Object {
	return Object{Ref: ref, UUID: s.objects[ref].str("uuid")}
}
