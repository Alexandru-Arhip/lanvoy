# lab-metal's IPMI interface: OpenIPMI's ipmi_sim, from Debian 13, which
# switches lab-metal's power through lab-chassis and libvirt's client. The
# base image is pinned by digest and the packages by version, and lab.sh tags
# the image with a digest of this directory's build files. See
# CONTRIBUTING.md.
FROM debian:trixie-slim@sha256:8aa5a7bf5a1955bddbe7d74fcdd0b91ab30e74362a8b73af672b0481b35b44a0

RUN apt-get update \
	&& apt-get install -y --no-install-recommends openipmi=2.0.37-1 libvirt-clients=11.3.0-3+deb13u3 \
	&& rm -rf /var/lib/apt/lists/*

COPY chassis.sh /usr/local/bin/lab-chassis
COPY start.sh /usr/local/bin/lab-ipmi

ENTRYPOINT ["/usr/local/bin/lab-ipmi"]
