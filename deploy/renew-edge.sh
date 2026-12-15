#!/bin/sh
# Certbot deploy hook. Keep the data and control lineages on different servers.
set -eu
umask 077
case ${RENEWED_LINEAGE:-} in
    /etc/letsencrypt/live/webapps-data) role=gateway; group=webapps-gw ;;
    /etc/letsencrypt/live/webapps-control) role=control-gateway; group=webapps-control ;;
    *) exit 0 ;;
esac

dest=/etc/webapps/$role
tmp=$(mktemp -d "$dest/.renew.XXXXXXXX")
trap 'rm -f "$tmp/pair" "$tmp/bundle" "$tmp/cert.pub" "$tmp/key.pub"; rmdir "$tmp"' EXIT
cat "$RENEWED_LINEAGE/fullchain.pem" "$RENEWED_LINEAGE/privkey.pem" > "$tmp/pair"
openssl x509 -in "$tmp/pair" -noout -checkend 86400
openssl x509 -in "$tmp/pair" -noout -pubkey > "$tmp/cert.pub"
openssl pkey -in "$tmp/pair" -pubout > "$tmp/key.pub"
cmp "$tmp/cert.pub" "$tmp/key.pub"

# CertFiles watches the mtime. Publish the whole pair in one rename for
# automatic reload on new handshakes, preserving existing connections.
install -o root -g "$group" -m 0640 "$tmp/pair" "$tmp/bundle"
mv -f "$tmp/bundle" "$dest/edge-bundle.pem"
