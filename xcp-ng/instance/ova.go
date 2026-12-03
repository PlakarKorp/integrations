package instance

import (
	"archive/tar"
	"bytes"
	"context"
	"fmt"
	"io"

	"github.com/PlakarKorp/integrations/xcp-ng/transfer"
)

// maxVMMetadataSize caps the XVA held in memory. Without snapshots it is
// tens of KB, NVRAM being the largest part.
const maxVMMetadataSize = 16 << 20

// vmMetadata downloads a metadata-only XVA of the VM: ova.xml with
// the VM, VBD, VIF and VDI records as XAPI exports them, without disk
// contents. VM.import reads it back. It is read whole so its size is known
// and a bad export fails the backup up front.
func vmMetadata(ctx context.Context, xfer *transfer.HTTP, vmUUID string) ([]byte, error) {
	rc, err := xfer.ExportMetadata(ctx, vmUUID)
	if err != nil {
		return nil, err
	}
	defer func() { _ = rc.Close() }()

	xva, err := io.ReadAll(io.LimitReader(rc, maxVMMetadataSize+1))
	if err != nil {
		return nil, fmt.Errorf("export metadata: %w", err)
	}
	if len(xva) > maxVMMetadataSize {
		return nil, fmt.Errorf("export metadata: larger than %d bytes", maxVMMetadataSize)
	}
	if err := checkXVA(xva); err != nil {
		return nil, fmt.Errorf("export metadata: %w", err)
	}
	return xva, nil
}

// checkXVA checks that xva is a tar starting with ova.xml, as every XVA
// does.
func checkXVA(xva []byte) error {
	hdr, err := tar.NewReader(bytes.NewReader(xva)).Next()
	if err != nil {
		return fmt.Errorf("not an xva: %w", err)
	}
	if hdr.Name != "ova.xml" {
		return fmt.Errorf("not an xva: starts with %q, not ova.xml", hdr.Name)
	}
	return nil
}
