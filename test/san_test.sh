#!/bin/bash
# Runs inside the VM as the "server": logs in to the LUN over two networks, then cuts one while writing.
# usage: san_test.sh IQN USER PASS
set -u
IQN=$1; U=$2; P=$3; ok() { echo "ok   $*"; }; bad() { echo "FAIL $*"; }
modprobe dm_multipath; modprobe iscsi_tcp
cat > /etc/multipath.conf <<M
defaults { 
 find_multipaths no
 path_grouping_policy multibus
 no_path_retry 12
 polling_interval 2
}
blacklist {
 device {
  vendor "ATA"
 }
}
M
for kv in node.session.auth.authmethod=CHAP node.session.auth.username=$U node.session.auth.password=$P node.conn[0].timeo.noop_out_interval=2 node.conn[0].timeo.noop_out_timeout=2 node.session.timeo.replacement_timeout=3; do
  k=${kv%%=*}; grep -vF "$k = " /etc/iscsi/iscsid.conf > /tmp/i && cp /tmp/i /etc/iscsi/iscsid.conf; echo "$k = ${kv#*=}" >> /etc/iscsi/iscsid.conf; done
systemctl restart iscsid multipathd
iscsiadm -m discovery -t st -p 10.9.1.1 | tee /tmp/disc
[ "$(grep -c "$IQN" /tmp/disc)" = 2 ] && ok "discovery returns both paths" || bad "discovery"
iscsiadm -m node -T $IQN -l | tail -2
sleep 4; udevadm settle; multipath -ll
D=$(ls /dev/mapper/ | grep -vE 'control|nas_' | head -1); D=/dev/mapper/$D
[ "$(multipath -ll | grep -c 'active ready running')" = 2 ] && ok "one disk, two active paths" || bad "paths"
dd if=/dev/urandom of=/tmp/pat bs=1M count=64 2>/dev/null; S=$(sha256sum < /tmp/pat)
( for i in 1 2 3 4; do dd if=/tmp/pat of=$D bs=1M oflag=direct seek=$((i*64)) 2>/dev/null || echo "write $i failed"; done ) > /tmp/w &
W=$!; sleep 1; iptables -I INPUT -d 10.9.1.1 -p tcp --dport 3260 -j DROP; iptables -I INPUT -s 10.9.1.1 -p tcp --sport 3260 -j DROP
T=$(date +%s); wait $W; echo "writes finished $(( $(date +%s) - T ))s after the cut"
[ ! -s /tmp/w ] && ok "writes survive losing one path" || { bad "writes"; cat /tmp/w; }
g=1; for i in 1 2 3 4; do [ "$(dd if=$D bs=1M iflag=direct skip=$((i*64)) count=64 2>/dev/null | sha256sum)" = "$S" ] || g=0; done
[ $g = 1 ] && ok "data intact after failover" || bad "data"
multipath -ll | grep -E 'faulty|active'
iptables -D INPUT -d 10.9.1.1 -p tcp --dport 3260 -j DROP; iptables -D INPUT -s 10.9.1.1 -p tcp --sport 3260 -j DROP
for i in $(seq 20); do [ "$(multipath -ll | grep -c 'active ready running')" = 2 ] && break; sleep 1; done
[ "$(multipath -ll | grep -c 'active ready running')" = 2 ] && ok "path comes back by itself" || { bad "path return"; multipath -ll; }
iscsiadm -m node -u >/dev/null; multipath -F
sed -i 's/^node.session.auth.password = .*/node.session.auth.password = wrongwrong12/' /etc/iscsi/iscsid.conf; iscsiadm -m node -o delete; iscsiadm -m discovery -t st -p 10.9.2.1 >/dev/null
iscsiadm -m node -T $IQN -l 2>&1 | grep -q 'authorization failure' && ok "wrong password refused" || bad "auth"
iscsiadm -m node -o delete
