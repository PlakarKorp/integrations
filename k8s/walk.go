package k8s

import (
	"bytes"
	"context"
	"io"
	"path"
	"slices"

	"github.com/PlakarKorp/integration-sdk"
	"golang.org/x/sync/errgroup"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/yaml"
)

type walkAction int

const (
	walkRecord walkAction = iota // report the type as failed in the snapshot
	walkSkip                     // resource deleted concurrently; safe to skip
	walkAbort                    // stop the world
)

func classifyListError(ctx context.Context, err error) walkAction {
	// let's first handle the context cancelled / deadline case.
	if ctx.Err() != nil {
		return walkAbort
	}

	switch {
	// lost the race, got something during the resource list that
	// disappearead afterward.  safe to skip, nothing much to do.
	case apierrors.IsNotFound(err), apierrors.IsMethodNotSupported(err):
		return walkSkip

	// our authentication got revoked, so every other call will
	// likely fail the same.
	case apierrors.IsUnauthorized(err):
		return walkAbort
	}

	// forbidden, etc ..., these needs to be recorded.
	return walkRecord
}

func (k *k8s) walkResources(ctx context.Context, records chan<- *integration.Record) error {
	resources, err := k.discover.ServerPreferredResourcesWithContext(ctx)
	if err != nil {
		return err
	}

	wg, ctx := errgroup.WithContext(ctx)
	wg.SetLimit(k.opts.MaxConcurrency)

	for _, resource := range resources {
		if err := ctx.Err(); err != nil {
			return err
		}

		groupVersion, err := schema.ParseGroupVersion(resource.GroupVersion)
		if err != nil {
			return err
		}

		for _, res := range resource.APIResources {
			// skip non-listable resources
			if !slices.Contains(res.Verbs, "list") {
				continue
			}

			if k.namespace != "" && !res.Namespaced {
				continue
			}

			gvr := groupVersion.WithResource(res.Name)

			wg.Go(func() error {
				list, err := k.dclient.Resource(gvr).Namespace(k.namespace).List(ctx, metav1.ListOptions{
					LabelSelector: k.labels,
				})
				if err != nil {
					switch classifyListError(ctx, err) {
					case walkRecord:
						ns := "_"
						if k.namespace != "" {
							ns = k.namespace
						}
						p := resourcePath(res.Namespaced, ns,
							groupVersion.WithKind(res.Kind), "")
						records <- integration.NewError(p, err)
						return nil
					case walkSkip:
						return nil
					default:
						return err
					}
				}

				for _, item := range list.Items {
					var (
						gvk  = item.GroupVersionKind()
						name = item.GetName() + ".yaml"
						ns   = "_"
					)

					if res.Namespaced {
						ns = item.GetNamespace()
					}

					if k.namespace != "" && k.namespace != ns {
						continue
					}

					p := resourcePath(res.Namespaced, ns, gvk, name)

					b, err := yaml.Marshal(item.Object)
					if err != nil {
						records <- integration.NewError(p, err)
						continue
					}

					finfo := integration.FileInfo{
						Lname:    name,
						Lsize:    int64(len(b)),
						Lmode:    0644,
						LmodTime: item.GetCreationTimestamp().Time,
					}

					records <- integration.NewRecord(p, "", finfo, nil,
						func() (io.ReadCloser, error) {
							return io.NopCloser(bytes.NewReader(b)), nil
						})
				}

				return nil
			})
		}
	}

	return wg.Wait()
}

func resourcePath(namespaced bool, ns string, gvk schema.GroupVersionKind, name string) string {
	// kubectl's notation: Pod.v1, Deployment.v1.apps
	kind := gvk.Kind + "." + gvk.Version
	if gvk.Group != "" {
		kind += "." + gvk.Group
	}

	if !namespaced {
		return path.Join("/.cluster", kind, name)
	}
	return path.Join("/", ns, "resources", kind, name)
}
