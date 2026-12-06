## Overview

`v0.1.0` is the initial release of `opentelemetry-go-compile-contrib`, hosting community-contributed compile-time instrumentations and supporting runtime packages (`pkg/runtime`) separated from [`opentelemetry-go-compile-instrumentation`](https://github.com/open-telemetry/opentelemetry-go-compile-instrumentation) (`otelc`).

- **Toolchain requirement**: All instrumentation packages in this release require `otelc >= v1.2.0`.
- **Supported instrumentations**: Includes compile-time instrumentations for HTTP/Web (`net/http`, `gin`, `fiber`, `echo`), RPC & Cloud (`grpc`, `aws-sdk-go-v2`, `k8s.io/client-go`, `linodego`, `stripe-go`), Databases & Caches (`database/sql`, `go-redis`, `mongo-driver`, `elastic`, `opensearch-go`, `gocql`, `clickhouse-go/v2`), Messaging (`kafka-go`, `amqp091-go`), GenAI (`openai-go`, `anthropic-sdk-go`, `google.golang.org/genai`), Logging correlation (`log`, `log/slog`, `logrus`, `zap`), and SDK/Runtime helpers. See the [README](https://github.com/open-telemetry/opentelemetry-go-compile-contrib/blob/v0.1.0/README.md#supported-instrumentations) for the full package table and [schemas/otelc-contrib](https://github.com/open-telemetry/opentelemetry-go-compile-contrib/tree/v0.1.0/schemas/otelc-contrib) for telemetry specifications.

### Added

- `clickhouse-go/v2` (`otelcclickhouse`): Add native API instrumentation (#54)
- `pkg/runtime`: Filter unwanted root spans (#51)
- `pkg/runtime`: Let instrumentation register resource detectors (#90)
- `pkg/runtime`: Add `SpanFromContextWithoutGLS` to read explicit context spans (#106)

### Fixed

- `pkg/runtime`: Keep the detected resource when one detector reports an error (#48)
- `pkg/runtime`: Leave a shutdown signal alone when it is ignored at startup (#57)
- `pkg/runtime`: Flush telemetry when main returns or the program calls `os.Exit` (#59)
- `database/sql` (`otelcsql`): Prevent Oracle password disclosure (#86)
- `database/sql` (`otelcsql`): Skip leading comments when naming the operation (#58)
- `database/sql` (`otelcsql`): Name client spans `"{operation} {namespace}"` (#53)
- `database/sql` (`otelcsql`): Report the first host of a ClickHouse host list (#49)
- `database/sql` (`otelcsql`): Look for the MySQL address parentheses only before the database name (#46)
- `database/sql` (`otelcsql`): Read the `"odbc:"` form and a capitalized database parameter of SQL Server DSNs (#50)
- `database/sql` (`otelcsql`): Read libpq key value strings the way libpq does (#47)
- `anthropic-sdk-go` (`otelcanthropic`): Split `NewClient` rule at ``v1.81.0`` for native tracing (#89)
- `google.golang.org/genai` (`otelcgenai`): Detect SSE content types case-insensitively (#98)
- `kafka-go` (`otelckafka`): Report the first broker when a writer has several (#52)
- `grpc` (`otelcgrpc`): Set client.address on server spans of RPCs that send no header (#100)
- `net/http` (`otelchttp`): Do not use the request Host for server metric attributes (#99)
- `net/http` (`otelchttp`): Skip the client span under an otelhttp span (#101)
- `k8s.io/client-go` (`otelcclientgo`): Hook `AddEventHandlerWithOptions` so informer spans reflect real handler execution time (#130)

### Changed

- `instrumentation/otel` (`otelcotel`): Add no imports from the SDK init and sdk/trace files (#56)

## What's Changed
* chore: initial repository setup by @darkraider01 in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/8
* ci: move security scanning to shared workflow by @opentelemetrybot in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/10
* chore(deps): update github actions by @renovate[bot] in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/2
* Update github actions (major) by @renovate[bot] in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/3
* chore(ci): use regular zizmor persona by @trask in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/13
* docs: migrate docs/instrument-guide.md from otelc with full history by @om7057 in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/11
* chore: address initial repo setup gaps and follow-up items by @darkraider01 in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/12
* fix(deps): update module github.com/golangci/golangci-lint/v2 to v2.14.0 by @renovate[bot] in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/14
* feat: migrate instrumentation/ and pkg/ to contrib repo by @amazingakai in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/9
* chore(deps): update module github.com/klauspost/compress to v1.18.7 [security] by @renovate[bot] in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/19
* fix(deps): update module github.com/golangci/golangci-lint/v2 to v2.15.0 by @renovate[bot] in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/16
* fix(deps): update go.opentelemetry.io/contrib/instrumentation/go.mongodb.org/mongo-driver/v2/mongo/otelmongo digest to e9cd3e0 by @renovate[bot] in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/17
* chore(deps): update github actions by @renovate[bot] in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/15
* feat: migrate test suite and CI workflows to contrib repo by @amazingakai in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/22
* refactor: drop runtime instrumentation by @amazingakai in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/23
* fix(deps): update module github.com/aws/aws-sdk-go-v2 to v1.48.0 by @renovate[bot] in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/27
* chore: sync upstream otelc changes (1689..1841) by @amazingakai in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/40
* fix: update intra-repo pseudo-versions to latest commit by @amazingakai in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/41
* fix(pkg/runtime): keep the detected resource when one detector reports an error by @vignesh2027 in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/48
* fix(instrumentation/database/sql): prevent Oracle password disclosure by @amazingakai in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/86
* fix(instrumentation/anthropic): split NewClient rule at v1.81.0 for native tracing by @Aryanbhargava18 in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/89
* docs: overhaul documentation for initial release by @amazingakai in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/43
* fix(instrumentation/database/sql): skip leading comments when naming the operation by @Elvand-Lie in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/58
* refactor(instrumentation/otel): add no imports from the SDK init and sdk/trace files by @Itz-Agasta in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/56
* feat(instrumentation): add clickhouse-go/v2 native API instrumentation by @akshatagarwl in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/54
* fix(instrumentation/database/sql): name client spans "{operation} {namespace}" by @akshatagarwl in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/53
* fix(instrumentation): correct version matrix lower bounds for stripe, linodego, and amqp091 by @Aryanbhargava18 in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/88
* fix(otelckafka): report the first broker when a writer has several by @vignesh2027 in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/52
* fix(database/sql): report the first host of a ClickHouse host list by @vignesh2027 in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/49
* fix(database/sql): look for the MySQL address parentheses only before the database name by @vignesh2027 in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/46
* fix(pkg/runtime): leave a shutdown signal alone when it is ignored at startup by @Elvand-Lie in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/57
* feat(runtime): filter unwanted root spans by @darkraider01 in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/51
* chore(deps): bump github.com/klauspost/compress from 1.18.0 to 1.18.7 in /.tools by @dependabot[bot] in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/32
* chore(deps): bump github.com/docker/cli from 28.3.0+incompatible to 29.2.0+incompatible in /.tools by @dependabot[bot] in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/31
* chore(deps): bump go.opentelemetry.io/otel/trace from 1.46.0 to 1.47.0 in /instrumentation/github.com/segmentio/kafka-go/otelckafka by @dependabot[bot] in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/24
* feat(pkg/runtime): let instrumentation register resource detectors by @wpessers in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/90
* chore: remove accidentally committed PLAN_PR2_DOCS.md by @amazingakai in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/114
* chore(renovate): enable auto-merge for non-major updates and align config by @kakkoyun in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/110
* fix(renovate): use platform auto-merge and drop the merge window by @kakkoyun in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/119
* fix(test): update commented query span name and bump vulnerable test dependencies by @kakkoyun in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/103
* test(integration): check parentless client span in TestRootFiltering by @Aryanbhargava18 in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/107
* chore(deps): update module go.opentelemetry.io/otel/trace to v1.47.0 [security] by @renovate[bot] in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/25
* fix(otelcgrpc): set client.address on server spans of RPCs that send no header by @vignesh2027 in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/100
* fix(database/sql): read the "odbc:" form and a capitalized database parameter of SQL Server DSNs by @vignesh2027 in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/50
* fix(database/sql): read libpq key value strings the way libpq does by @vignesh2027 in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/47
* fix(otelchttp): do not use the request Host for server metric attributes by @vignesh2027 in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/99
* feat(pkg/runtime): add SpanFromContextWithoutGLS to read explicit context spans by @Aryanbhargava18 in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/106
* fix(instrumentation): detect SSE content types case-insensitively by @Aryanbhargava18 in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/98
* fix(instrumentation/k8s.io/client-go): hook AddEventHandlerWithOptions so informer spans reflect real handler execution time by @om7057 in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/130
* chore(release): add multimod release automation and v0.1.0 config by @amazingakai in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/124
* chore(deps): update module github.com/go-git/go-git/v5 to v5.19.2 [security] by @renovate[bot] in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/135
* docs: reorganize README instrumentation table, move root span filtering, and update telemetry contract guides by @amazingakai in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/131
* test(ci): include test-e2e in test-latestlibrun and test-versionmatrix by @Aryanbhargava18 in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/108
* test(ci): expand versionmatrix across otelc versions by @Aryanbhargava18 in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/109
* chore(ci): shard test-integration-coverage across runners by @Aryanbhargava18 in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/136
* fix(pkg/runtime): flush telemetry when main returns or the program calls os.Exit by @Elvand-Lie in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/59
* fix(instrumentation/net/http): skip the client span under an otelhttp span by @kakkoyun in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/101
* docs: explain duplicate spans with otelhttp, otelgin and otelgrpc by @kakkoyun in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/102
* test(integration): skip version-gated amqp and anthropic subtests on older bounds by @amazingakai in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/141
* chore(release): address post-merge review feedback from #124 by @amazingakai in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/138
* chore(ci): harden release workflow and use github.token by @amazingakai in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/142

## New Contributors
* @darkraider01 made their first contribution in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/8
* @opentelemetrybot made their first contribution in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/10
* @renovate[bot] made their first contribution in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/2
* @trask made their first contribution in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/13
* @om7057 made their first contribution in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/11
* @amazingakai made their first contribution in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/9
* @vignesh2027 made their first contribution in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/48
* @Aryanbhargava18 made their first contribution in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/89
* @Elvand-Lie made their first contribution in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/58
* @Itz-Agasta made their first contribution in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/56
* @akshatagarwl made their first contribution in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/54
* @dependabot[bot] made their first contribution in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/32
* @wpessers made their first contribution in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/90
* @kakkoyun made their first contribution in https://github.com/open-telemetry/opentelemetry-go-compile-contrib/pull/110

**Full Changelog**: https://github.com/open-telemetry/opentelemetry-go-compile-contrib/commits/v0.1.0
