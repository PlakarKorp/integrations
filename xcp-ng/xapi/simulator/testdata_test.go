package simulator_test

// captureDir holds what TestCapture recorded from a real pool master.
const captureDir = "testdata/xcp-ng-8.3.0"

// Placeholders in captured params and error data, for values that differ
// between pools.
const (
	phSession = "<session>"
	phVM      = "<vm>"
	phVMUUID  = "<vm-uuid>"
	phVDI     = "<vdi>"
	phVDIUUID = "<vdi-uuid>"
)

// errorCase is a call and the error XAPI answered.
type errorCase struct {
	Name    string   `json:"name"`
	Method  string   `json:"method"`
	Params  []any    `json:"params"`
	Message string   `json:"message"`
	Data    []string `json:"data"`
}

// exportCase is an export_raw_vdi request and how XAPI answered.
type exportCase struct {
	Name          string            `json:"name"`
	Query         map[string]string `json:"query"`
	Status        int               `json:"status"`
	ContentLength bool              `json:"content_length"`
}

// destroyObservations is what is left of a snapshot after each way of
// destroying it.
type destroyObservations struct {
	// VDI.destroy on a snapshot disk, then VM.destroy.
	VDIDestroyRemovesVBD     bool `json:"vdi_destroy_removes_vbd"`
	VDIDestroyUpdatesVMVBDs  bool `json:"vdi_destroy_updates_vm_vbds"`
	VDIDestroyUpdatesSource  bool `json:"vdi_destroy_updates_source_snapshots"`
	VMDestroyRemovesVBDs     bool `json:"vm_destroy_removes_vbds"`
	VMDestroyKeepsVDIs       bool `json:"vm_destroy_keeps_vdis"`
	VMDestroyUpdatesParent   bool `json:"vm_destroy_updates_parent_snapshots"`
	VMDestroyLeavesVDIUnused bool `json:"vm_destroy_leaves_vdi_without_vbds"`
}

// Captured record keys, class/kind.
const (
	recVM      = "VM"
	recDiskVBD = "VBD/Disk"
	recCDVBD   = "VBD/CD"
	recDiskVDI = "VDI/Disk"
	recISOVDI  = "VDI/ISO"
	recDiskSR  = "SR/user"
	recISOSR   = "SR/iso"
)
