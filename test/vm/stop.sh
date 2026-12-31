#!/bin/bash
# 立刻關掉 $VM 的虛擬機，像拔掉電源。
VM=${VM:-/tmp/vm}
[ -f "$VM/pid" ] || exit 0
p=$(cat "$VM/pid"); kill "$p" 2>/dev/null
for _ in $(seq 100); do kill -0 "$p" 2>/dev/null || break; sleep 0.2; done
rm -f "$VM/pid"
