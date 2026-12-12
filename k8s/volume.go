package k8s

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"path"
	"strings"

	"github.com/PlakarKorp/integration-sdk"
	"github.com/PlakarKorp/integrations/k8s/tee"
	"sigs.k8s.io/yaml"
)

// volumeRestore restores the data of a PVC, one record at a time.
type volumeRestore struct {
	exp *tee.Exporter

	// the backed up PVC, as <ns>/<name>
	claim string

	// stripped from the data records
	prefix string
}

// startVolume creates the PVC described by the config.yaml record, in ns
// if set, then starts restoring its data from the records under prefix.
func (k *k8s) startVolume(ctx context.Context, record *integration.Record, ns, prefix string) (*volumeRestore, error) {
	b, err := io.ReadAll(record.Reader)
	if err != nil {
		return nil, fmt.Errorf("failed to read %q: %w", record.Pathname, err)
	}

	pvc, err := pvcfrom(b)
	if err != nil {
		return nil, fmt.Errorf("failed to parse %q as pvc: %w", record.Pathname, err)
	}

	claim := pvc.Namespace + "/" + pvc.Name

	// apply() is going to remap the manifest anyway, keep track of
	// the right namespace.
	if ns != "" {
		pvc.Namespace = ns
	}

	b, err = yaml.Marshal(pvc)
	if err != nil {
		return nil, fmt.Errorf("failed to marshal %q as pvc: %w", record.Pathname, err)
	}

	if err := k.apply(ctx, record.Pathname, bytes.NewReader(b)); err != nil {
		return nil, fmt.Errorf("failed to apply pvc %q: %w", record.Pathname, err)
	}

	exp, err := k.exporterfor(ctx, pvc)
	if err != nil {
		return nil, fmt.Errorf("failed to restore pvc %q: %w", record.Pathname, err)
	}

	return &volumeRestore{exp: tee.New(ctx, exp), claim: claim, prefix: prefix}, nil
}

// push restores record, which must be under the prefix, and returns its
// result.  The error is set only if the exporter failed and can't take
// more records.
func (v *volumeRestore) push(record *integration.Record) (*integration.Result, error) {
	pathname := strings.TrimPrefix(record.Pathname, v.prefix)
	newrecord := *record
	newrecord.Pathname = pathname
	newrecord.FileInfo.Lname = path.Base(pathname)

	res, err := v.exp.Push(&newrecord)
	if err != nil {
		return record.Error(err), err
	}
	return &integration.Result{Record: *record, Err: res.Err}, nil
}

// wait closes the exporter and waits for it to be done.
func (v *volumeRestore) wait() error {
	return v.exp.Wait()
}

// volumePath splits a pathname under the <ns>/pvc/<name> directory of a
// volume: rest is config.yaml, data or under data/.  <ns> is missing when
// the restore started from inside the namespace.  Old backups never match:
// there pvc could only be a namespace, followed by a group and a Kind.
func volumePath(pathname string) (string, string, bool) {
	parts := strings.Split(strings.TrimPrefix(pathname, "/"), "/")
	for _, i := range []int{1, 0} {
		if len(parts) < i+3 || parts[i] != "pvc" {
			continue
		}

		rest := strings.Join(parts[i+2:], "/")
		if rest == "config.yaml" || parts[i+2] == "data" {
			return "/" + strings.Join(parts[:i+2], "/"), rest, true
		}
	}
	return "", "", false
}
