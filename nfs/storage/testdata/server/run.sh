# Serves /srv/<sec> over NFSv3 and NFSv4 to that security flavor only, and
# the realm NFS.TEST. The user alice, uid 1001, owns /srv/<sec>/alice; the
# key of their principal is in /alice.keytab.
set -e

cat > /etc/krb5.conf <<EOF
[libdefaults]
	default_realm = NFS.TEST
	dns_lookup_kdc = false
	rdns = false
[realms]
	NFS.TEST = {
		kdc = 127.0.0.1
	}
EOF
mkdir -p /etc/krb5kdc /var/lib/krb5kdc
cat > /etc/krb5kdc/kdc.conf <<EOF
[kdcdefaults]
	kdc_ports = 88
	kdc_tcp_ports = 88
[realms]
	NFS.TEST = {
		database_name = /var/lib/krb5kdc/principal
		key_stash_file = /etc/krb5kdc/stash
	}
EOF
kdb5_util create -s -r NFS.TEST -P master
kadmin.local -q "addprinc -randkey alice"
kadmin.local -q "ktadd -k /alice.keytab alice"
kadmin.local -q "addprinc -randkey nfs/server.nfs.test"
kadmin.local -q "ktadd -k /etc/krb5.keytab nfs/server.nfs.test"
krb5kdc

# Without a mapping to a user, principals are anonymous.
cat > /etc/idmapd.conf <<EOF
[General]
Domain = nfs.test
Local-Realms = NFS.TEST
EOF
useradd -u 1001 alice
mkdir -p /var/run/ganesha
{
	echo "NFS_CORE_PARAM { Protocols = 3, 4; MNT_Port = 32767; allow_set_io_flusher_fail = true; }"
	echo "NFSV4 { Minor_Versions = 0, 1, 2; Graceless = true; }"
	echo "NFS_KRB5 { PrincipalName = \"nfs/server.nfs.test\"; KeytabPath = /etc/krb5.keytab; Active_krb5 = true; }"
	id=1
	for sec in sys krb5 krb5i krb5p; do
		mkdir -p /srv/$sec/alice
		chown alice /srv/$sec/alice
		echo "EXPORT { Export_Id = $id; Path = /srv/$sec; Pseudo = /srv/$sec; SecType = $sec;"
		echo "	Access_Type = RW; Squash = No_Root_Squash; Protocols = 3, 4; Transports = TCP; FSAL { Name = VFS; } }"
		id=$((id + 1))
	done
} > /etc/ganesha/ganesha.conf

rpcbind -w
exec ganesha.nfsd -F -L /dev/stdout -f /etc/ganesha/ganesha.conf
