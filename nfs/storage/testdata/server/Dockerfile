# NFS-Ganesha and a Kerberos KDC, for integration_test.go.
FROM debian:trixie-slim
RUN apt-get update && DEBIAN_FRONTEND=noninteractive apt-get install -y --no-install-recommends \
	nfs-ganesha nfs-ganesha-vfs rpcbind netbase krb5-kdc krb5-admin-server krb5-user \
	&& rm -rf /var/lib/apt/lists/*
# The overlay file system cannot hand out file handles; a volume can.
VOLUME /srv
COPY run.sh /run.sh
ENTRYPOINT ["sh", "/run.sh"]
