# Test image for install.sh on Alpine: busybox adduser/addgroup, no systemd.
FROM alpine:3.25@sha256:deacde40308b959536d03736c06b3d40e090189155a25fe244ec5c606cf9dc2e
LABEL stackstead.test="image"
RUN apk add --no-cache curl ca-certificates openssh-keygen tar
