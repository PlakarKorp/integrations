# A Samba AD domain controller: realm PLAKAR.TEST, host dc, user plakar, share
# data. Samba keeps NT ACLs in security.* xattrs, so it provisions at start and
# needs to run privileged.
FROM alpine:3.22
RUN apk add --no-cache samba-dc krb5 py3-cryptography
COPY start.sh /start.sh
CMD ["/bin/sh", "/start.sh"]
