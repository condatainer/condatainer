# IBM Spectrum LSF Community Edition on one machine, to test LSF jobs that run a container.
#
# README.md says how to get the archive, build and run.
#
# - glibc is 2.28, the oldest that CondaTainer's Apptainer runs on.
# - The management host and the one node are this container, unless LSF_HEAD and LSF_NODES are set.
# - Never push the image. IBM's license does not allow passing LSF on.
FROM rockylinux:8

RUN dnf -y install \
      diffutils ed file findutils glibc-langpack-en hostname iproute libnsl mpich ncurses-compat-libs \
      net-tools perl-interpreter procps-ng psmisc tar gzip which \
 && dnf clean all \
 && useradd -m lsfadmin \
 && useradd -m lsfuser

ARG LSF_VERSION=10.2.0.15
ARG ACCEPT_LICENSE=N

# The archive is mounted, so it does not grow the image.
COPY <<'SCRIPT' /install-lsf.sh
#!/bin/bash
set -e
if [ "$ACCEPT_LICENSE" != Y ]; then
  echo "Read IBM's license, then build with --build-arg ACCEPT_LICENSE=Y" >&2
  exit 1
fi
mkdir /tmp/lsf && cd /tmp/lsf
archive=/download/lsfsce$LSF_VERSION-x86_64.tar.Z
if [ ! -f "$archive" ]; then
  echo "lsfsce$LSF_VERSION-x86_64.tar.Z is not in the folder given as the lsf build context" >&2
  exit 1
fi
tar -xzf "$archive" --strip-components=2 --wildcards '*/lsf/*.tar.Z'
tar -xzf lsf*_lsfinstall_linux_x86_64.tar.Z
cd lsf*_lsfinstall
cat >my.config <<CONF
LSF_TOP="/opt/lsf"
LSF_ADMINS="lsfadmin"
LSF_CLUSTER_NAME="test"
LSF_MASTER_LIST="$(hostname)"
LSF_TARDIR="/tmp/lsf"
SILENT_INSTALL="Y"
LSF_SILENT_INSTALL_TARLIST="all"
ACCEPT_LICENSE="Y"
CONF
./lsfinstall -f my.config || true
# lsfinstall can fail and still exit 0.
if [ ! -f /opt/lsf/conf/profile.lsf ]; then
  cat Install.err Install.log >&2
  exit 1
fi
printf '%s\n' 'LSF_STRICT_CHECKING=ENHANCED' 'LSB_RESOURCE_ENFORCE="memory cpu"' >>/opt/lsf/conf/lsf.conf
ln -s /opt/lsf/conf/profile.lsf /etc/profile.d/lsf.sh
rm -rf /tmp/lsf
SCRIPT
RUN --mount=type=bind,from=lsf,target=/download \
    ACCEPT_LICENSE="$ACCEPT_LICENSE" LSF_VERSION="$LSF_VERSION" bash /install-lsf.sh

# The host names are known only when the container starts, so LSF is set up then.
COPY <<'SCRIPT' /entrypoint.sh
#!/bin/bash
# LSF_HEAD is the management host, this one by default. LSF_NODES are the machines that run jobs.
me=$(hostname); head=${LSF_HEAD:-$me}; nodes=${LSF_NODES:-$me}
sed -i "s/^LSF_MASTER_LIST=.*/LSF_MASTER_LIST=\"$head\"/" /opt/lsf/conf/lsf.conf
sed -i "s/^\(master_hosts[[:space:]]*\)(.*)/\1($head)/" /opt/lsf/conf/lsbatch/test/configdir/lsb.hosts
hosts=$(for node in $nodes; do echo "$node ! ! 1 (mg)"; done)
awk -v hosts="$hosts" '
  /^Begin[ \t]+Host/ { print; print "HOSTNAME model type server RESOURCES"; print hosts; skip = 1; next }
  /^End[ \t]+Host/ { skip = 0 }
  !skip' /opt/lsf/conf/lsf.cluster.test >/tmp/cluster && cat /tmp/cluster >/opt/lsf/conf/lsf.cluster.test
# Memory limits need cgroup controllers, which a cgroup v2 passes on only when it holds no process itself.
if [ -f /sys/fs/cgroup/cgroup.controllers ]; then
  mkdir -p /sys/fs/cgroup/init
  for pid in $(cat /sys/fs/cgroup/cgroup.procs); do echo "$pid" >/sys/fs/cgroup/init/cgroup.procs; done 2>/dev/null
  echo '+cpuset +cpu +memory +pids' >/sys/fs/cgroup/cgroup.subtree_control
fi
# LSF does not start while a name is unknown, and the other machine may still be starting.
# It also looks up the name of an address, which Docker answers with a container name, so it gets its own list.
for name in $(printf '%s\n' $head $nodes | sort -u); do
  for _ in $(seq 60); do getent hosts "$name" >/dev/null && break; sleep 1; done
  echo "$(getent ahostsv4 "$name" | awk '{ print $1; exit }') $name"
done >/opt/lsf/conf/hosts
. /opt/lsf/conf/profile.lsf
"$LSF_SERVERDIR/lsf_daemons" start
exec "$@"
SCRIPT
RUN chmod 755 /entrypoint.sh

ENTRYPOINT ["/entrypoint.sh"]
CMD ["bash"]
