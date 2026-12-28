#!/bin/bash
# After "rootlock_test.py lock" and a shutdown of the VM: looks at its disk from outside. $1: mounted root file system
R=$1; ok() { if eval "$2"; then echo "ok   $1"; else echo "FAIL $1"; fi; }
ok "root has no password" "grep -qE '^root:(!|\*)' $R/etc/shadow"
ok "first account is locked" "grep -qE '^ubu:!' $R/etc/shadow && grep -q '^ubu:.*nologin' $R/etc/passwd"
ok "nobody in sudo, adm or docker" "! grep -E '^(sudo|adm|docker):' $R/etc/group | grep -qE ':(.*,)?ubu(,|\$)'"
ok "sudo, su and pkexec have no rights" "! find $R/usr/bin/{sudo,su,pkexec} -perm /6000 | grep -q ."
ok "no SSH keys for root" "[ ! -e $R/root/.ssh/authorized_keys ]"
ok "no login on the console" "[ \$(readlink $R/etc/systemd/system/getty@.service) = /dev/null ]"
ok "console menu on" "[ -L $R/etc/systemd/system/multi-user.target.wants/nas-console.service ]"
ok "cloud-init off" "[ ! -d $R/etc/cloud ] || [ -e $R/etc/cloud/cloud-init.disabled ]"
ok "boot menu has a password" "grep -q '^password_pbkdf2 nas' $R/boot/grub/grub.cfg"
ok "starts without a password" "grep -m1 '^menuentry' $R/boot/grub/grub.cfg | grep -q -- --unrestricted"
ok "no recovery entries" "! grep -q 'recovery mode' $R/boot/grub/grub.cfg"
