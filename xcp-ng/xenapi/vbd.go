package xenapi

import "context"

type VBDService struct {
	objects[VBDRecord]
}

// VBD.type values.
const (
	VBDTypeDisk   = "Disk"
	VBDTypeCD     = "CD"
	VBDTypeFloppy = "Floppy"
)

// Create plugs vbd.VDI into slot vbd.Userdevice of vbd.VM, both existing.
func (s VBDService) Create(ctx context.Context, vbd VBDRecord) (VBDRef, error) {
	otherConfig := vbd.OtherConfig
	if otherConfig == nil {
		otherConfig = map[string]string{}
	}
	qosParams := vbd.QoSAlgorithmParams
	if qosParams == nil {
		qosParams = map[string]string{}
	}
	var ref VBDRef
	err := s.rpc.Call(ctx, "VBD.create", &ref, map[string]any{
		"VM":                   vbd.VM,
		"VDI":                  vbd.VDI,
		"userdevice":           vbd.Userdevice,
		"bootable":             vbd.Bootable,
		"mode":                 vbd.Mode,
		"type":                 vbd.Type,
		"unpluggable":          vbd.Unpluggable,
		"empty":                vbd.VDI.IsNull(),
		"other_config":         otherConfig,
		"qos_algorithm_type":   vbd.QoSAlgorithmType,
		"qos_algorithm_params": qosParams,
	})
	return ref, err
}

// Destroy unplugs the disk from its VM, which must not be running. The VDI
// stays.
func (s VBDService) Destroy(ctx context.Context, vbd VBDRef) error {
	return s.rpc.Call(ctx, "VBD.destroy", nil, vbd)
}

// VBDRecord holds the VBD.get_record fields we use.
type VBDRecord struct {
	UUID string `json:"uuid"`
	VM   VMRef  `json:"VM"`
	VDI  VDIRef `json:"VDI"`
	Type string `json:"type"`

	// Userdevice is the device slot the disk is plugged into ("0", "1", ...)
	Userdevice  string            `json:"userdevice"`
	Bootable    bool              `json:"bootable"`
	Mode        string            `json:"mode"`
	Unpluggable bool              `json:"unpluggable"`
	OtherConfig map[string]string `json:"other_config"`

	// The QoS fields hold the I/O priority of the disk.
	QoSAlgorithmType   string            `json:"qos_algorithm_type"`
	QoSAlgorithmParams map[string]string `json:"qos_algorithm_params"`
}
