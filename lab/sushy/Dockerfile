# The lab's management interfaces: sushy-tools, OpenStack's Redfish emulator,
# driving the lab's machines through libvirt. The Metal3 project's image
# brings sushy-tools with libvirt's Python bindings and every library it
# needs; account management came after that image's build and after
# sushy-tools' latest release, so the package from the commit that brought it
# takes the place of the one inside. The source archive is checked against
# its SHA-256, and lab.sh tags the image with the commit; change both
# together. See CONTRIBUTING.md.
FROM quay.io/metal3-io/sushy-tools@sha256:58de01b7705179245872a7917a9dc0a1e3fbeac2dad0a848fa700134d37dfeb3

ADD --checksum=sha256:3d9e29653cbba0315406158833e723666430bca07ab2d96fec3d6d62cb0a48d0 \
	https://github.com/openstack/sushy-tools/archive/30fd6a95d0f74a0cce2c6a31b9583162ba7c12d9.tar.gz /tmp/sushy-tools.tar.gz

# The whole package directory, templates included, which installing from the
# archive leaves out without git.
RUN set -eu; \
	package=$(python3 -c 'import os, sushy_tools; print(os.path.dirname(sushy_tools.__file__))'); \
	tar -xzf /tmp/sushy-tools.tar.gz -C /tmp; \
	rm -rf "$package"; \
	mv /tmp/sushy-tools-30fd6a95d0f74a0cce2c6a31b9583162ba7c12d9/sushy_tools "$package"; \
	rm -rf /tmp/sushy-tools*
