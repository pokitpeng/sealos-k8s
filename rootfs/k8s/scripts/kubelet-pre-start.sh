#!/bin/bash
# Copyright © 2022 sealos.
#
# Licensed under the Apache License, Version 2.0 (the "License");
# you may not use this file except in compliance with the License.
# You may obtain a copy of the License at
#
#     http://www.apache.org/licenses/LICENSE-2.0
#
# Unless required by applicable law or agreed to in writing, software
# distributed under the License is distributed on an "AS IS" BASIS,
# WITHOUT WARRANTIES OR CONDITIONS OF ANY KIND, either express or implied.
# See the License for the specific language governing permissions and
# limitations under the License.
#
# Modified for sealos-k8s: resilient modprobe on modern Linux kernels.

for mod in overlay bridge br_netfilter ip_vs ip_vs_rr ip_vs_wrr ip_vs_sh; do
  modprobe -- "$mod" >/dev/null 2>&1 || true
done

# Kernel 4.19+ rebranded nf_conntrack_ipv4 to nf_conntrack
if ! modprobe -- nf_conntrack >/dev/null 2>&1; then
  modprobe -- nf_conntrack_ipv4 >/dev/null 2>&1 || true
fi

sysctl --system || true
swapoff --all || true

if [ -f /etc/selinux/config ] && grep -q 'SELINUX=enforcing' /etc/selinux/config; then
  sed -i 's/SELINUX=enforcing/SELINUX=disabled/g' /etc/selinux/config
  setenforce 0 || true
fi
