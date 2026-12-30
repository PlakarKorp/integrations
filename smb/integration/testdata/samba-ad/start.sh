#!/bin/sh
set -e
rm -f /etc/samba/smb.conf
samba-tool domain provision --realm=PLAKAR.TEST --domain=PLAKAR --server-role=dc \
	--dns-backend=NONE --adminpass='Adminpass1!' --host-name=dc >/dev/null
samba-tool domain passwordsettings set --complexity=off >/dev/null
samba-tool user create plakar 'Testpass1!' >/dev/null
samba-tool user setexpiry plakar --noexpiry >/dev/null
samba-tool domain exportkeytab /plakar.keytab --principal=plakar@PLAKAR.TEST >/dev/null
mkdir -p /share && chmod 0777 /share
printf '[data]\n\tpath = /share\n\tread only = no\n\tvfs objects = dfs_samba4 acl_xattr streams_xattr\n' >> /etc/samba/smb.conf
printf '[libdefaults]\n\tdefault_realm = PLAKAR.TEST\n\tdns_lookup_kdc = false\n[realms]\n\tPLAKAR.TEST = {\n\t\tkdc = 127.0.0.1\n\t}\n' > /etc/krb5.conf
exec samba -F --debug-stdout -d 1
