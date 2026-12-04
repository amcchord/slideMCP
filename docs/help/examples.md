# Slide MCP example questions

Each entry pairs a plain-English user question with the canonical first
tool call. Use these as suggestions to the user, or as your own routing
table when the user is vague.

## Health and inventory

- "Are all my Slide boxes healthy?" -> `slide_overview operation=health`
- "What clients/devices/agents do we have?" -> `slide_overview operation=inventory`
- "Show me everything for ACME." -> `slide_overview operation=for_client name_hint=ACME`
- "Tell me about DC-01." -> `slide_overview operation=for_device name_hint=DC-01`

## Backups

- "Did backups run last night for ACME?" -> `slide_backups operation=status_for_client name_hint=ACME hours=24`
- "Did the file server back up?" -> `slide_backups operation=recent_for_agent name_hint=fileserver`
- "Why did the backup fail on Bob's laptop?" -> `slide_backups operation=recent_for_agent name_hint=bob` (then inspect last error_message)
- "Start a backup of the SQL box now." -> `slide_backups operation=start name_hint=sql`
- "Pause backups on this machine for 4 hours." -> `slide_agents operation=pause_backups name_hint=...` (with paused_until=RFC3339)

## Files and restores

- "Find Q4-budget.xlsx on Bob's laptop." -> `slide_files operation=search name_hint=bob search_term=Q4-budget`
- "Show me every snapshot that has C:\\Users\\bob\\Documents\\Q4-budget.xlsx." -> `slide_files operation=versions name_hint=bob path=C:\\Users\\bob\\Documents\\Q4-budget.xlsx`
- "Restore Tuesday's version." -> `slide_files operation=create_restore snapshot_id=... device_id=...`
- "Push it back to C:\\SlideRestore on the laptop." -> `slide_files operation=create_push ...`

## Recovery (BCDR / DR)

- "Boot a recovery VM from yesterday's snapshot of DC-01." -> first `slide_snapshots operation=recent_for_agent name_hint=DC-01`, then `slide_recovery operation=boot_vm snapshot_id=... device_id=...`
- "Give me an RDP file for the booted VM." -> `slide_recovery operation=get_rdp_bookmark virt_id=...`
- "Export this snapshot as a VHDX." -> `slide_recovery operation=export_image snapshot_id=... device_id=... image_type=vhdx`
- "Set up a DR network so the VM can reach the internet." -> `slide_recovery operation=create_network type=standard internet=true ...`

## Microsoft 365 (SaaS Backup)

- "Which Microsoft 365 tenants do we back up?" -> `slide_saas operation=list_tenants`
- "Recover Bob's deleted email about the Q3 contract." -> `slide_saas operation=search name_hint=Bob application_type=exchange query="Q3 contract"`, then `create_download_link` or `restore_to_cloud`
- "Give me a download link for the Finance site's Budget folder from yesterday." -> `slide_saas operation=list_snapshots name_hint=Finance`, `browse`, then `create_download_link`
- "Back up Alice's mailbox now." -> `slide_saas operation=start_backup name_hint=alice`

## Hyper-V and NAS protection

- "Protect the VMs on our Hyper-V host." -> `slide_agents operation=list_hypervisor_capable_agents`, `connect_hypervisor`, `list_hypervisor_vms`, then `protect_vm` (billable - confirm first)
- "Back up the finance NAS share." -> `slide_agents operation=create_nas device_id=... nas_unc_path=\\\\nas01\\finance ...` (billable - confirm first)

## Alerts and triage

- "What unresolved alerts do I have? Sort worst first." -> `slide_alerts operation=triage`
- "Is my Slide storage almost full anywhere?" -> `slide_alerts operation=triage` (look for `device_storage_space_*`)
- "Mark this alert resolved." -> `slide_alerts operation=update alert_id=... resolved=true`
- "What alert types can Slide raise?" -> `slide_alerts operation=list_types`

## Audit and compliance

- "What changed in the last 24 hours?" -> `slide_audit operation=recent hours=24`
- "Who deleted that snapshot?" -> `slide_audit operation=list audit_action_name=snapshot_deleted`
- "Show me every action on agent X." -> `slide_audit operation=list audit_resource_type_name=agent` (then filter by resource_id)

## Client reports

- "Set up a monthly backup report for ACME." -> `slide_clients operation=create_report name_hint=ACME ...`, then `set_report_schedule`
- "Send ACME's report now." -> `slide_clients operation=send_report report_id=...` (emails the client - confirm first)

## Admin and billing

- "List my Slide users." -> `slide_admin operation=list_users`
- "Change the account-level alert email addresses." -> `slide_admin operation=update_account alert_emails=[...]`
- "How many Slide licenses do we have?" -> `slide_admin operation=list_subscriptions`
- "Download last month's invoice." -> `slide_admin operation=list_invoices`, then `get_invoice_pdf invoice_id=...` (saved locally; returns the file path)

## When in doubt

- "I don't know where to start." -> `slide_help operation=getting_started`
- "What can this thing do?" -> `slide_help operation=what_can_you_do`
- "Help me restore a file." -> use the `/slide.restore-file` prompt.
