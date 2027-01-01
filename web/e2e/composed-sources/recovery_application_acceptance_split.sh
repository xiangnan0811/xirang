#!/usr/bin/env bash
# Sourced only by recovery_application_acceptance_core.sh. Linux x86_64,
# local KVM, a matching packaged kernel/module tree, Docker and QEMU required.
# XR_QEMU_USR optionally points at the usr/ of an unpacked distribution QEMU.
# No host bridges, taps, mounts inside guests, or automatic downloads.
set -euo pipefail

prepare_split_guests() (
  set -euo pipefail
  local guest="$work/guest" kernel=${XR_GUEST_KERNEL:-/boot/vmlinuz-linux} version lib
  [[ $EUID != 0 && -r /dev/kvm && -w /dev/kvm && $(uname -m) == x86_64 ]]
  version=$(file -b "$kernel" | sed -n 's/.* version \([^ ]*\) .*/\1/p')
  [[ $version =~ ^[a-zA-Z0-9._+-]+$ && -d /usr/lib/modules/$version/kernel ]]
  cp "$kernel" "$work/kernel"
  mkdir -p "$guest"/{etc/ssh,usr/bin,usr/lib,dev,sys,proc,run,tmp,root,home/fixture,var/lib,var/empty,restore,storage}
  cd "$guest"
  mkdir -p usr/share/empty.sshd
  ln -s usr/lib lib; ln -s usr/lib lib64; ln -s usr/bin bin; ln -s usr/bin sbin; ln -s /run var/run
  # Copy only public programs, their dependencies and kernel modules. No
  # host daemon state, configuration, users, or SSH keys enter the image.
  local programs=(/usr/bin/{bash,cat,chmod,chown,cp,cut,date,df,dirname,env,find,findmnt,grep,head,id,ip,iptables,ip6tables,iptables-save,iptables-restore,ip6tables-save,ip6tables-restore,ls,mkdir,modprobe,mount,mv,readlink,realpath,rm,rmdir,rsync,sed,sh,sha256sum,sleep,sort,stat,tar,test,touch,tr,uname,wc,awk,sshd,python3,docker,dockerd,docker-init,docker-proxy,containerd,containerd-shim-runc-v2,runc} /usr/lib/ssh/{sshd-auth,sshd-session} /usr/lib/docker/cli-plugins/docker-compose)
  programs+=(/usr/bin/{timeout,getent,ss,curl})
  cp -L --parents "${programs[@]}" .
  cp -a --parents /usr/lib/xtables .
  local py
  py=$(python3 -I -c 'import sysconfig;print(sysconfig.get_path("stdlib"))')
  tar -C / --exclude='site-packages' --exclude='__pycache__' -cf - "${py#/}" | tar -xf -
  while read -r lib; do cp -L "$lib" usr/lib/; done < <(ldd "${programs[@]}" "$py"/lib-dynload/*.so /usr/lib/xtables/*.so 2>/dev/null | awk '/=> \// {print $3} /^\s*\// && /ld-linux/ {print $1}' | sort -u)
  cp -L /usr/lib/ld-linux-x86-64.so.2 usr/lib/
  local mods=/usr/lib/modules/$version
  cp --parents "$mods"/modules.* .
  cp -a --parents "$mods"/kernel/{net,crypto,arch/x86/crypto,fs,drivers/net,drivers/virtio,drivers/block,lib} .
  printf 'root:x:0:0::/root:/bin/bash\nnobody:x:65534:65534::/var/empty:/bin/sh\nfixture:x:%s:%s::/home/fixture:/bin/bash\n' "$(id -u)" "$(id -g)" >etc/passwd
  printf 'root:x:0:\nnobody:x:65534:\nfixture:x:%s:\ndocker:x:32001:fixture\n' "$(id -g)" >etc/group
  printf '127.0.0.1 localhost\n' >etc/hosts
  printf 'passwd: files\ngroup: files\nhosts: files\n' >etc/nsswitch.conf
  : >etc/resolv.conf
  ssh-keygen -q -t ed25519 -N '' -C fixture -f "$work/guest-key"
  cp "$work/guest-key.pub" etc/ssh/authorized_keys
  cat >etc/ssh/sshd_config <<'CONF'
HostKey /etc/ssh/host
AuthorizedKeysFile /etc/ssh/authorized_keys
PasswordAuthentication no
KbdInteractiveAuthentication no
UsePAM no
AllowUsers fixture
AuthenticationMethods publickey
PermitRootLogin no
DisableForwarding yes
Subsystem sftp internal-sftp
CONF
  cat >init <<'INIT'
#!/bin/bash
set -eu
export PATH=/usr/bin:/bin HOME=/root
mount -t proc proc /proc
mount -t sysfs sys /sys
mount -t devtmpfs dev /dev
mkdir -p /dev/pts /dev/shm /run/sshd /sys/fs/cgroup
mount -t devpts devpts /dev/pts
mount -t tmpfs tmpfs /dev/shm
mount -t cgroup2 none /sys/fs/cgroup
chmod 1777 /tmp
chmod 755 / /etc /etc/ssh /usr /usr/bin /usr/lib /home /run /var /var/empty /bin /lib /lib64
chmod 644 /etc/ssh/authorized_keys /etc/{passwd,group,hosts,nsswitch.conf,resolv.conf}
chmod 600 /etc/ssh/host
mount --make-rshared /
modprobe virtio_pci
modprobe virtio_blk
modprobe virtio_net
modprobe ext4
modprobe vxlan
modprobe esp4
modprobe ip_vs
modprobe overlay
mount -t ext4 /dev/vda /storage
mkdir -p /storage/{restore,docker,containerd}
mount --bind /storage/restore /restore
mount --bind /storage /var/lib
chown fixture:fixture /restore /home/fixture
read -r side </etc/side
echo "xr-$side" >/proc/sys/kernel/hostname
ip link set lo up
ip link set eth0 up
ip addr add 10.0.2.15/24 dev eth0
if [[ $side == 0 ]]; then
  chown fixture /dev/vdb /dev/vdc
else
  ip link set eth1 up
  ip addr add 192.168.88.$side/24 dev eth1
fi
# A separate negative run keeps the control plane healthy but simulates an
# unavailable encrypted data plane entirely inside the disposable guests.
if grep -qw xr_drop_esp /proc/cmdline; then iptables -A OUTPUT -p esp -j DROP; fi
/usr/bin/sshd -t -f /etc/ssh/sshd_config
/usr/bin/sshd -D -e -f /etc/ssh/sshd_config &
exec /usr/bin/dockerd --host=unix:///run/docker.sock --group=docker --storage-driver=overlay2 --feature containerd-snapshotter=false --log-level=warn
INIT
  chmod 755 init
  chmod -R a+rX usr
  local side
  for side in 0 1 2 3 4; do
    if [[ $side -gt 2 && ${XR_CORE_MODE:-} != split ]]; then break; fi
    echo "$((side > 2 ? side - 2 : side))" >etc/side
    ssh-keygen -q -t ed25519 -N '' -C guest -f etc/ssh/host
    printf '[127.0.0.1]:%s %s\n' "$((22220+side))" "$(cat etc/ssh/host.pub)" >>"$work/guest-hosts"
    find . -print0 | cpio --quiet -0 -o -H newc --owner=0:0 | zstd -q -1 -T1 >"$work/initrd$side"
    rm etc/ssh/host etc/ssh/host.pub
    truncate -s 12G "$work/disk$side"
    mkfs.ext4 -q -F "$work/disk$side"
  done
)

# This branch runs inside the same private bwrap network and PID namespaces
# as Core. The only outside device is KVM. Management is loopback-only and
# the inter-guest Ethernet segment is a socket pair without a host route.
run_split_guests() (
  set -euo pipefail
  [[ $EUID != 0 && $(readlink /proc/self/ns/net) != '' && $(grep -c : /proc/net/dev) == 1 && -f guest-key ]]
  local side peer host id fault=''
  if [[ ${XR_CORE_MODE:-} == split-failure ]]; then fault=xr_drop_esp; fi
  local -a guests=()
  local -a sides devices
  case ${XR_GUEST_SET:-first} in
    source) sides=(0) ;;
    first) sides=(1 2) ;;
    successor) sides=(3 4) ;;
    *) exit 2 ;;
  esac
  stop_guests() {
    for id in "${guests[@]}"; do kill -TERM "$id" 2>/dev/null || :; done
    for id in "${guests[@]}"; do wait "$id" 2>/dev/null || :; done
  }
  trap stop_guests EXIT
  for side in "${sides[@]}"; do
    if [[ $side == 0 ]]; then
      devices=(-drive file=pg.tar,format=raw,if=virtio,readonly=on -drive file=client.tar,format=raw,if=virtio,readonly=on)
    else
      peer=listen; ((side % 2)) || peer=connect
      devices=(-netdev "socket,id=peer,$peer=127.0.0.1:$((22330+${sides[0]}))" -device "virtio-net-pci,netdev=peer,mac=52:54:00:00:20:0$side")
    fi
    LD_LIBRARY_PATH=/vmm/lib /vmm/bin/qemu-system-x86_64 -L /vmm/share/qemu \
      -nodefaults -no-user-config -no-reboot -display none -monitor none -serial "file:guest$side.log" \
      -machine q35,accel=kvm,memory-backend=ram -cpu host -smp 2 -m 2048 \
      -object "memory-backend-file,id=ram,size=2048M,mem-path=ram$side,share=on" \
      -kernel kernel -initrd "initrd$side" -append "console=ttyS0 quiet panic=1 rdinit=/init net.ifnames=0 $fault" \
      -drive "file=disk$side,format=raw,if=virtio" \
      -netdev "user,id=admin,restrict=on,hostfwd=tcp:127.0.0.1:$((22220+side))-:22" -device "virtio-net-pci,netdev=admin,mac=52:54:00:00:10:0$side" \
      "${devices[@]}" </dev/null &
    guests+=("$!")
    # Wait for each Engine before connecting its peer.
    host=$((22220+side))
    if ! timeout 60 bash -c 'until ssh -n -F /dev/null -o BatchMode=yes -o ConnectTimeout=2 -o StrictHostKeyChecking=yes -o UserKnownHostsFile="$PWD/guest-hosts" -i guest-key -p "$1" fixture@127.0.0.1 docker version --format "{{.Server.Version}}" 2>ssh-ready.log; do kill -0 "$2" || exit 1; sleep 1; done' _ "$host" "$!"; then
      cat ssh-ready.log >&2
      head -12 "guest$side.log" >&2
      exit 1
    fi
  done
  if [[ $# == 0 ]]; then
    echo ready
    # The test owns stdin. EOF also reaps the guests on test interruption.
    read -r _ || :
  else
    "$@"
  fi
)
