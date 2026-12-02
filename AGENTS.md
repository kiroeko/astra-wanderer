# Project preferences

- After completing and verifying a change in this repository, commit the task's changes to local Git. Keep unrelated working-tree changes out of the commit.
- Keep detailed project documentation in the repository's top-level `docs/` tree, grouped by subject. Use the root `README.md` as the index and link to the relevant guide when adding a topic.
- During development, support a single current v1 server protocol, schema, and replay format. Update both ends together. After a schema change, start from an empty database and treat obsolete development data as disposable. Remove obsolete readers, fallbacks, compatibility flags, and development-data migrations. Keep current-session recovery, idempotency, and integrity validation.
- For authorized Windows cleanup, a `test.ps1` script can hold the PowerShell deletion commands and be run separately. Verify the resolved absolute targets before recursive deletion.
