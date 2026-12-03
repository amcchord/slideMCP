# Slide glossary

The terms below are always interpreted in the Slide sense, not the
generic IT sense. When a user says "device" or "agent" without context,
assume the Slide meaning if any other Slide vocabulary is in the
conversation.

## Core entities

- **client** (`c_xxxxxxxxxxxx`) - an MSP customer or organisational
  unit. Devices, agents, and alerts are grouped by client.

- **device** (`d_xxxxxxxxxxxx`) - a physical Slide backup appliance
  (the "Slide box"). Lives in a client's office or rack. Stores
  snapshots locally and replicates them to Slide's cloud.

- **agent** (`a_xxxxxxxxxxxx`) - the API's handle for a protected
  system. Usually a Slide Agent installed on a Windows or Linux server,
  workstation, or laptop; it can also be a Hyper-V VM protected
  agentlessly through a hypervisor, or an SMB NAS share backed up by
  the Slide box (`agent_type` = `windows`, `linux`, or `nas`). Reports
  to a single device and backs up on a schedule.

- **protected system** - the server, endpoint, VM, or NAS share that
  Slide protects (Slide Console also says "protected machine"). Agents
  are the addressable proxy.

- **hypervisor** (`hv_xxxxxxxxxxxx`) - a connected Hyper-V host. Slide
  discovers its VMs (identified by a UUID) and can protect them
  agentlessly; `slide_agents operation=protect_vm` turns a VM into a
  billable protected system.

- **snapshot** (`s_xxxxxxxxxxxx`) - a single point-in-time backup of
  an agent, created only by a successful backup. Restore points are
  snapshots. Verified snapshots have `verify_boot_status` /
  `verify_service_status` set.

- **file restore** (`fr_xxxxxxxxxxxx`) - an active session that mounts
  a snapshot's filesystem so it can be browsed or pushed back to a
  protected system (a push is `frp_xxxxxxxxxxxx`). Time-limited; gets
  cleaned up automatically.

- **VM** / **virtual machine** (`virt_xxxxxxxxxxxx`) - a recovery VM
  booted from a snapshot on the Slide box or in the Slide Cloud
  ("virtualization" in Slide Console). Has VNC + optional RDP access.
  Purpose `disaster` notifies Slide Support; `test` does not. Note that
  `v_` is a *volume* id, not a VM.

- **image export** (`ie_xxxxxxxxxxxx`) - an on-demand export of a
  snapshot as a VHD/VHDX/VMDK/QCOW2/RAW disk image, optionally exposed
  over SMB, NFS, or iSCSI, for use outside the Slide appliance.

- **alert** (`al_xxxxxxxxxxxx`) - an unresolved condition raised by a
  device, agent, hypervisor, or SaaS tenant. Carries an API `priority`
  and `category`; `slide_alerts operation=list_types` returns the full
  alert-type catalog. Common types: `device_storage_space_critical`,
  `agent_backup_failed`, `agent_not_checking_in`.

- **report** (`rep_xxxxxxxxxxxx`) - a saved per-client BCDR summary
  that Slide can email to recipients on a schedule (`slide_clients`).

- **audit entry** (`aud_xxxxxxxxxxxx`) - a single row in the account
  audit log. Records who did what to which resource and when.

## Backup vocabulary

- **backup run** - one execution of an agent's scheduled or on-demand
  backup. Lives in `slide_backups`; produces a snapshot on success.
- **backup schedule** - per-agent interval + start/end hours + day mask
  controlling when backups are allowed to run.
- **retention policy** - per-agent rule for how long snapshots are kept
  locally. Presets: `lean`, `balanced`, `comprehensive`.
- **file index** - per-agent flag enabling cross-snapshot file search.
  Required for `slide_files operation=search` to work.
- **pause / resume** - per-agent control to halt backups until a
  timestamp or indefinitely.
- **NAS backup** - file-level backup of an SMB share, performed by the
  Slide box with no software on the NAS (`slide_agents operation=create_nas`).

## SaaS Backup (Microsoft 365) vocabulary

Slide SaaS Backup protects Microsoft 365 with no Slide box involved.
All of it lives in `slide_saas`.

- **tenant** (`tnt_xxxxxxxxxxxx`) - a customer's Microsoft 365
  organization, linked to a Slide client.
- **resource** (`res_xxxxxxxxxxxx`) - a protected thing inside a
  tenant: a user (mailbox / OneDrive), a SharePoint site, a group or
  Team. Protection can be toggled per resource; Auto-Protect covers new
  ones automatically.
- **application** (`app_xxxxxxxxxxxx`) - one data type of a resource,
  such as Exchange mail, OneDrive files, or a SharePoint library.
- **recovery point** (`snp_xxxxxxxxxxxx`) - a point-in-time SaaS
  backup of an application. The API calls these "snapshots".
- **discovery** - a scan of a tenant that finds new resources
  (`job_xxxxxxxxxxxx`, like SaaS backups).
- **Share Link** / download link - a restore (`rst_...`) packaged as a
  time-limited download link; can be revoked, revived, or limited.
- **cloud restore** - a restore written back into a Microsoft 365
  resource. `in_place_overwrite` replaces live data and requires `full`
  mode.

## Recovery vocabulary

- **boot VM** - create a recovery VM from a snapshot. Lives in
  `slide_recovery operation=boot_vm`.
- **DR network** - a virtual network on the Slide device that booted
  VMs can attach to. Supports IPSec, port-forwards, and WireGuard
  peers for external access.
- **RDP bookmark** - a downloadable `.rdp` file generated for a
  running VM so the operator can connect with Windows Remote Desktop.
- **service verification** - the per-snapshot health check that boots
  the snapshot in a sandbox and confirms Windows services come up
  cleanly. Status appears as `verify_service_status` on snapshots.

## MSP / BCDR vocabulary

- **BCDR** - business continuity and disaster recovery. Slide is a
  BCDR product.
- **RTO** - recovery time objective. How fast you can restore service.
- **RPO** - recovery point objective. How much data you might lose.
  Defined by the agent's backup interval.
- **failover** - switching production workload over to a recovery VM
  during an outage.
- **DR runbook** - the documented procedure for failing over a
  protected system. `/slide.dr-runbook` generates one from real data.
