# Project preferences

- After completing and verifying a change in this repository, commit the task's changes to local Git. Keep unrelated working-tree changes out of the commit.
- Keep detailed project documentation in the repository's top-level `docs/` tree, grouped by subject. Use the root `README.md` as the index and link to the relevant guide when adding a topic.
- Before the first public release, maintain a single current v1 protocol, schema, and replay format. Update both ends together and remove obsolete version readers, fallbacks, compatibility flags, and development-data migrations. Keep current-session recovery, idempotency and integrity validation.
- For authorized Windows cleanup, a `test.ps1` script can hold the PowerShell deletion commands and be run separately. Verify the resolved absolute targets before recursive deletion.
