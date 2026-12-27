# OpenPBS on one machine, to test PBS jobs that run a container.
#
#   docker build -t openpbs:23.06.06 .
#   docker run -dit --privileged --name openpbs -h pbs openpbs:23.06.06
#   docker exec -it openpbs su - pbsuser
#
# - glibc is 2.28, the oldest that CondaTainer's Apptainer runs on.
# - --privileged lets Apptainer run inside the container.
# - The server, the scheduler and the one node are this container. pbsuser submits.
#   PBS answers a few seconds after the container starts.
# - MPICH is in /usr/lib64/mpich/bin. Put it on PATH before submitting an MPI job.
# - For MPI across two machines, use compose.yaml, which sets PBS_HEAD and PBS_NODES.
# - Job history is off, the PBS default. As root, to turn it on:
#     qmgr -c "set server job_history_enable=True"
FROM rockylinux:8

ARG OPENPBS_VERSION=23.06.06

RUN dnf -y install dnf-plugins-core epel-release \
 && dnf config-manager --set-enabled powertools \
 && dnf -y install \
      autoconf automake libtool make gcc gcc-c++ swig perl tar gzip \
      cjson-devel expat-devel hwloc-devel libedit-devel libical-devel ncurses-devel \
      openssl-devel postgresql-devel python3-devel tcl-devel tk-devel zlib-devel \
      libX11-devel libXext-devel libXft-devel libXt-devel \
      postgresql-server postgresql-contrib procps-ng hostname which sudo \
 && dnf clean all

RUN curl -fsSL "https://github.com/openpbs/openpbs/archive/refs/tags/v${OPENPBS_VERSION}.tar.gz" | tar -xz -C /usr/src \
 && cd "/usr/src/openpbs-${OPENPBS_VERSION}" \
 && ./autogen.sh \
 && ./configure --prefix=/opt/pbs \
 && make -j"$(nproc)" \
 && make install \
 && /opt/pbs/libexec/pbs_postinstall \
 && chmod 4755 /opt/pbs/sbin/pbs_iff /opt/pbs/sbin/pbs_rcp \
 && rm -rf "/usr/src/openpbs-${OPENPBS_VERSION}" \
 && useradd -m pbsuser

# MPI across machines starts its ranks over ssh. The key is for this test image only.
RUN dnf -y install mpich openssh-server openssh-clients && dnf clean all \
 && ssh-keygen -A \
 && su - pbsuser -c 'mkdir -m 700 .ssh && ssh-keygen -q -t rsa -N "" -f .ssh/id_rsa && cp .ssh/id_rsa.pub .ssh/authorized_keys && printf "StrictHostKeyChecking no\nLogLevel ERROR\n" >.ssh/config && chmod 600 .ssh/*'

ENV PATH=/opt/pbs/bin:/opt/pbs/sbin:$PATH

# The host name is known only when the container starts, so PBS is set up then.
COPY <<'SCRIPT' /entrypoint.sh
#!/bin/bash
# PBS_HEAD is the machine with the server, this one by default. PBS_NODES are the machines that run jobs.
me=$(hostname); head=${PBS_HEAD:-$me}
[ "$me" = "$head" ] && server=1 || server=0
sed -i -e "s/^PBS_SERVER=.*/PBS_SERVER=$head/" -e '/^PBS_START_/d' /etc/pbs.conf
printf 'PBS_START_%s\n' "SERVER=$server" "SCHED=$server" "COMM=$server" MOM=1 >>/etc/pbs.conf
printf '$clienthost %s\n$usecp *:/home /home\n' "$head" >/var/spool/pbs/mom_priv/config
# PBS does not start while a name is unknown, and the other machine may still be starting.
for name in $head ${PBS_NODES:-}; do
  for _ in $(seq 60); do getent hosts "$name" >/dev/null && break; sleep 1; done
done
rm -f /run/nologin
/usr/sbin/sshd
/etc/init.d/pbs start
if [ "$server" = 1 ]; then
  for node in ${PBS_NODES:-$me}; do
    qmgr -c "list node $node" >/dev/null 2>&1 || qmgr -c "create node $node"
  done
  qmgr -c "set server flatuid=True"
fi
exec "$@"
SCRIPT
RUN chmod 755 /entrypoint.sh

ENTRYPOINT ["/entrypoint.sh"]
CMD ["bash"]
