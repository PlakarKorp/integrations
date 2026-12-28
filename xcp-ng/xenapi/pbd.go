package xenapi

type PBDService struct {
	objects[PBDRecord]
}

// PBDRecord holds the PBD.get_record fields we use. A PBD is the link
// between a host and an SR.
type PBDRecord struct {
	UUID string  `json:"uuid"`
	Host HostRef `json:"host"`
	SR   SRRef   `json:"SR"`
	// CurrentlyAttached is whether the host can use the SR right now.
	CurrentlyAttached bool `json:"currently_attached"`
}
