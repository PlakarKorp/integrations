# kubernetes integration

This integration allows [plakar][plakar] to backup and restore
[kubernetes][kubernetes] resources, PersistentVolumes and KubeVirt
Virtual Machines, both via the CSI driver snapshot feature (preferred)
or without.

[plakar]:     https://plakar.io/
[kubernetes]: https://kubernetes.io/


## Configuration

- `kubeconfig_file`: optional, point to a kube config file.  Defaults to `~/.kube/config`.
- `kubeconfig`: optional, content of a kube config passed inline.  Takes precedence over `kubeconfig_file`.
- `kubelet_image`: optional, used only for PVC backups.  Defaults to a recent version of the kubelet image.
- `fs_access`: optional.  Sets the file access capabilities granted to the kubelet pod:
  - Defaults to `read` on backup and `full` on restore.
  - `default` grants no extra capabilities
  - `read` adds `DAC_READ_SEARCH`
  - `full` adds `DAC_OVERRIDE`, `CHOWN`, `FOWNER` and `FSETID`
  - Restores without `full` do not restore file ownership.
  - The pod runs as root whenever capabilities are added.  Under Pod Security
    Admission, `full` needs the `baseline` level in the PVC's namespace, and
    `read` needs `privileged`: `DAC_READ_SEARCH` is not allowed by `baseline`.
- `service_account`: optional, used only for PVC and VM disk backups and restores.  Service
  account of the kubelet pod, in the namespace of the PVC.  Its token is not
  mounted: it only lets an admission policy allow root and the capabilities of
  `fs_access` to this pod alone.
- `node_affinity`: optional, used only for PVC and VM disk backups and restores.  Node affinity of the kubelet pod, written as the YAML or JSON body of a pod's `spec.affinity.nodeAffinity`.
- `labels`: optional, used only for `k8s:` backups.  Limits the manifests, and the PVCs and VMs whose data is backed up, to the ones matching the given labels.
- `volume_snapshot_class`: the volume snapshot class to use for CSI-based PVC backups.  Required for `k8s+csi:`, and for `k8s:` unless `data` or `csi` is `false`.
- `data`: optional, used only for `k8s:` backups.  Defaults to `true`: the data of the PVCs is backed up along with the manifests.  `false` backs up the manifests only, without the `pvc` directories.
- `csi`: optional, used only for `k8s:` backups with data.  Defaults to `true`: each PVC is backed up from a CSI snapshot, and the disks of a VM from a VirtualMachineSnapshot.  `false` backs up the live PVCs instead: they must not be mounted elsewhere as ReadWriteOnce, and the data may change while it is read.
- `ignore_resources`: optional, used only for configuration restore.  Semicolon-separated list of `group/Kind` to leave out of the restore.

plakar's ignore patterns (`-ignore` and `-ignore-file`) are honoured on PVC and VM
disk backups: they're rewritten against the mount point inside the kubelet pod
and handed to the importer running there, so the excluded files are never read
nor sent over the wire.  Write them against the paths as they appear in the
snapshot, i.e. including the `/<disk>/data/` prefix for VM disks.


## Permissions

[`rbac.yaml`](rbac.yaml) carries the roles the integration needs, split in
six: PVC data (`k8s+csi` and `k8s+pvc`), manifest backup (`k8s:`), manifest
restore, and the inventory.  They differ enormously in scope, so apply only the
ones you actually use: a single account holding all is basically a cluster-admin.

Manifest backup might deserves a second look before granting it.  The walk asks
the discovery API for every listable resource type and lists them all, Secrets
included, so anyone who can run that backup, or read the snapshot, can read
every Secret in the cluster.

The `*/*` rule in `rbac.yaml` is what a *complete* manifest backup needs, not a
hard requirement: grant less and the backup still runs, recording every
resource type it was refused as an error instead of failing.  That is a
reasonable way to keep plakar away from Secrets.

The file is written for plakar running inside the cluster.  Driving it from
outside with a kubeconfig needs three changes:

- the `plakar` namespace and the ServiceAccounts are not used at all;
- every binding's subject becomes whatever identity the kubeconfig
  authenticates as, rather than a ServiceAccount:

		subjects:
		  - kind: User
		    name: plakar
		    apiGroup: rbac.authorization.k8s.io

- `plakar-pvc-portforward` has to be applied too, because the connection to
  the pod is tunnelled through the apiserver instead of going over the pod
  network.

RBAC has no schema validation, and as a cluster admin every check you run comes
back allowed, so verify against the identity the rules are written for:

	$ kubectl auth can-i list deployments.apps \
	    --as=system:serviceaccount:plakar:plakar-resources-backup


## Examples

Backup the `foo` namespace, its resources and the data of its PVCs and
VMs:

	$ plakar backup -o volume_snapshot_class=my-snapclass k8s:/foo

The snapshot is laid out so that a restore applies everything in order:
the cluster-scoped manifests, then the PVCs filled with their data, then
the resources that mount them.

	/.cluster/<Kind.version.group>/<name>.yaml
	/<namespace>/pvc/<name>/config.yaml
	/<namespace>/pvc/<name>/data/...
	/<namespace>/resources/<Kind.version.group>/<name>.yaml

Leave out the namespace to back up the whole cluster: each namespace
can then be restored on its own, from `abcd:/<namespace>`.

Restore all the `StatefulSet`s in the `foo` namespace:

	$ plakar restore -to k8s: abcd:/foo/resources/StatefulSet.v1.apps

Restore them into the `bar` namespace instead of the one they were
backed up from:

	$ plakar restore -to k8s:/bar abcd:/foo/resources/StatefulSet.v1.apps

The namespace is created if missing, and cluster-scoped resources are
left out.  References to the old namespace *inside* the objects, like
the subjects of a RoleBinding, are not rewritten.

Restore only the `data` PVC of `foo`, along with its data, as the `bar`
namespace:

	$ plakar restore -to k8s:/bar abcd:/foo/pvc/data

Backup only the resources applied to a kubernetes cluster:

	$ plakar backup -o data=false k8s:/

Restore all the `StatefulSet`s in the `foo` namespace from it:

	$ plakar restore -to k8s: abcd:/foo/resources/StatefulSet.v1.apps

Backup the PVC `my-pvc` in the `storage` namespace:

	$ plakar backup -o volume_snapshot_class=my-snapclass k8s+csi:/storage/my-pvc

Same, but leaving out the `lost+found` that ext4 puts at the root of the
volume.  It belongs to the filesystem, not to the data, and restoring it
over the one already there could fail:

	$ plakar backup -ignore /lost+found \
	    -o volume_snapshot_class=my-snapclass k8s+csi:/storage/my-pvc

Restore inside a new, pristine, PersistentVolumeClaim:

	$ kubectl create -f -
	apiVersion: v1
	kind: PersistentVolumeClaim
	metadata:
	  name: pristine
	  namespace: storage
	spec:
	  resources:
		requests:
		 storage: 1Gi
	  accessModes:
	   - ReadWriteOnce
	$ plakar restore -to k8s+pvc:/storage/pristine abcdef:

of course it's possible to restore the data inside an already existing PVC as well.

Backup the virtual machine `my-vm` in the `vms` namespace:

	$ plakar backup k8s+vm:/vms/my-vm

No `volume_snapshot_class` in this case, since the snapshotting is done
by kubevirt.

Restore that same VM:

	$ plakar restore -to k8s+vm: abcdef:


## Inventory tags

The inventory reports the labels of namespaces, PVCs and VMs as
`key=value` tags.  Label keys cannot contain `:`, so a `plakar.io/`
prefix is reported as `plakar:`.  To suggest a data class and an
environment to the control plane:

	$ kubectl label pvc my-data plakar.io/data-class=gold plakar.io/env=prod

Namespaces given with `k8s_filter_namespaces` are not fetched, so they
carry no tags.


## Caveats

If an object belongs to the source cluster, it is not restored.  This
includes PV and, for example, Endpoints.  The endpoints controller
rebuilds them from the Service selector, so trying to apply them
manually is going to just generate conflicts.

The exception is a Service without a selector, whose `Endpoints` are
written by hand and point to something else, like an external database
for instance.  Nothing recreates these, so they won't be restored.
The `Endpoints` API is deprecated since kubernetes 1.33 onwards.
