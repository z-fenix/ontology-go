# Engineering Guidelines for Coding Agents (`AGENTS.md`)

All AI agents and contributors working in `ontology-go` MUST adhere to the following rules at all times:

## 1. Domain-Semantic Naming Only (No Milestone / Phase Naming)

- **Strictly prohibited**: Never use roadmap milestone, phase, or work-package labels (such as `M1`, `M2`, `M3`, `M4`, `m1_`, `m2_`, `Phase1`, `WP1`, `Step2`) in:
  - Go source filenames or frontend module filenames (e.g. use `compile_derived.go`, never `compile_m2.go`);
  - Test filenames, test function names (`Test...`), or test helper types/functions (e.g. use `spatial_struct_test.go` and `TestFunctionTypesStructAndDatasourceSchemas`, never `m3_spatial_struct_test.go` or `TestM3Schemas`);
  - SQL migration filenames or headers (e.g. use `000012_object_sets.up.sql`, never `000012_m2_object_sets.up.sql`);
  - Code comments, OpenAPI / JSON Schema descriptions, `Makefile` targets, or `README.md` feature headings.
- Always name files, migrations, types, and tests after their **enduring domain concept or architectural responsibility**. Milestone identifiers belong exclusively in planning documents (`docs/roadmap.md`).

## 2. Never Silently Adopt Adapted, Fallback, or Subset Versions — Always Ask the User First

- **Strictly prohibited**: Never unilaterally substitute a degraded fallback, hand-rolled protocol subset, silent version-adaptation shim, or weakened verification step without explicitly asking the user first.
- Whenever any of the following situations arises, **stop and ask the user to choose** before implementing:
  1. **Database & Infrastructure Versions / Extensions**: Do not substitute JSONB/application-level shims for native database types or extensions (such as PostGIS `GEOGRAPHY(Point, 4326)`), and keep local Compose (`docker-compose.dev.yaml`) and CI (`.github/workflows/ci.yml`) synchronized on the user-approved latest database version (`postgis/postgis:19-3.7`).
  2. **Official / Battle-Tested Libraries vs. Custom Shims**: Do not hand-roll wire-protocol or file-format subsets (e.g. Kafka, MySQL, Parquet, S3) merely to avoid touching `go.mod`. Always ask the user whether to adopt mature pure-Go ecosystem libraries (`twmb/franz-go`, `go-sql-driver/mysql`, `parquet-go/parquet-go`, `aws-sdk-go-v2`) versus a standard-library adapter.
  3. **Runtime Cross-Version Adaptation (e.g. Scenarios vs. Ontology Versions)**: Never silently auto-migrate or roll forward user state (such as Copy-on-Write `Scenarios`) across ontology version changes. Default to explicit blocking (`409 SCENARIO_VERSION_CHANGED`) and require explicit user confirmation (via API or `web/console`) before upgrading/adapting to a newer ontology version.
  4. **Verification Toolchain Availability**: If a required type-checker, compiler, or linter (`mypy`, `javac`, `helm`, etc.) is missing on the host machine, ask the user whether to install it or run it in Docker rather than silently falling back to a weaker check.
