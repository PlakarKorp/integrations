package instance

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"maps"
	"regexp"
	"slices"
	"strings"

	"github.com/PlakarKorp/integration-sdk"
	"github.com/PlakarKorp/integrations/xcp-ng/xenapi"
)

// oldNICsPath is where backups held the NICs before nicsPath.
const oldNICsPath = "/nics.json"

// maxConfigSize caps the JSON files of a backup held in memory.
const maxConfigSize = 16 << 20

var diskPathRe = regexp.MustCompile(`^/block-storage/disk-([0-9]+)/(\.METADATA\.json|disk\.raw)$`)

// restoreSource is the backup a restore reads, as far as it has read it. The
// files at the root sort before the disks, so they are all there when the
// first disk arrives.
type restoreSource struct {
	config *xenapi.VMRecord
	nics   []nic
	disks  map[string]*restoreDisk // by slot
	slots  []string                // of all the VM's disks, nil in older backups
}

type restoreDisk struct {
	metadata *disk
	// vdi is the new disk it was written to.
	vdi xenapi.VDIRef
}

// writeDisk writes the contents of a disk to a new one, and sets its vdi.
type writeDisk func(ctx context.Context, slot string, d *restoreDisk, r io.Reader) error

// walk goes over the records to the end, and hands the disks to write.
func (s *restoreSource) walk(ctx context.Context, records <-chan *integration.Record, results chan<- *integration.Result, write writeDisk) error {
	s.disks = map[string]*restoreDisk{}
	for {
		select {
		case <-ctx.Done():
			return ctx.Err()
		case record, ok := <-records:
			if !ok {
				return nil
			}
			if err := s.readFile(ctx, record, write); err != nil {
				err = fmt.Errorf("%s: %w", record.Pathname, err)
				select {
				case results <- &integration.Result{Record: *record, Err: err}:
				case <-ctx.Done():
				}
				// Closing a disk may first read all that is left of it.
				go func() { _ = record.Close() }()
				return err
			}
			select {
			case results <- record.Ok():
			case <-ctx.Done():
				return ctx.Err()
			}
		}
	}
}

func (s *restoreSource) readFile(ctx context.Context, record *integration.Record, write writeDisk) error {
	switch {
	case record.Err != nil:
		return record.Err
	case record.IsXattr, record.FileInfo.IsDir(), record.Pathname == vmMetadataPath:
		return nil
	case record.Pathname == vmConfigPath:
		return decodeFile(record, &s.config)
	case record.Pathname == nicsPath, record.Pathname == oldNICsPath:
		return decodeFile(record, &s.nics)
	case record.Pathname == disksPath:
		return decodeFile(record, &s.slots)
	}

	match := diskPathRe.FindStringSubmatch(record.Pathname)
	if match == nil {
		return errors.New("not part of a vm backup")
	}
	slot, name := match[1], match[2]
	d := s.disks[slot]
	if d == nil {
		d = &restoreDisk{}
		s.disks[slot] = d
	}
	if name == ".METADATA.json" {
		return decodeFile(record, &d.metadata)
	}
	if d.metadata == nil {
		return errors.New("arrived before its metadata")
	}
	return write(ctx, slot, d, record.Reader)
}

func decodeFile(record *integration.Record, out any) error {
	return json.NewDecoder(io.LimitReader(record.Reader, maxConfigSize)).Decode(out)
}

// checkDisks fails if a disk of the VM never arrived, or without contents.
func (s *restoreSource) checkDisks() error {
	for _, slot := range sortedSlots(s.disks) {
		if s.disks[slot].vdi.IsNull() {
			return fmt.Errorf("disk %s has no contents in the backup", slot)
		}
	}
	if s.slots == nil {
		if len(s.disks) == 0 {
			return errors.New("no disks in the backup")
		}
		log.Printf("xcp-ng: the backup has no %s, cannot tell whether a disk is missing: restored %d", disksPath, len(s.disks))
		return nil
	}
	var missing []string
	for _, slot := range s.slots {
		if s.disks[slot] == nil {
			missing = append(missing, slot)
		}
	}
	if len(missing) > 0 {
		return fmt.Errorf("disks %s of the vm are not in the backup", strings.Join(missing, ", "))
	}
	return nil
}

// sortedSlots returns the slots of m in the order of the VM's drives.
func sortedSlots[D any](m map[string]D) []string {
	return slices.SortedFunc(maps.Keys(m), func(a, b string) int {
		return cmp.Compare(deviceSlot(a), deviceSlot(b))
	})
}
