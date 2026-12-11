# Effective Rules Dry Run

Analysis tasks resolve which rules will run based on an analysis profile, the
application selected for the analysis, the addon to run the analysis, and the provider
extensions attached to the addon.

A dry run is an analysis-like task whose output is the effective ruleset and rule list
instead of analysis findings. It is intended for callers that want to preview or inspect
the ruleset and rule list a profile resolves to. The full ruleset/rule dump is attached
to the task report (`effective-rules.yaml`); the report `result` carries a summary.

## Task kind

The hub seeds the task kind `analysis-dry-run` and a dedicated `analysis-dry-run` addon
with `DRY_RUN=true`; see `internal/k8s/seed/resources/task.yaml`,
`internal/k8s/seed/resources/addon.yaml`, and the operator templates.

Like analytical tasks, a dry-run task is created through the tasks API with a `data`
document. Unlike an analysis task, it does not run the analyzer or write an analysis
manifest to the application. Instead, it writes a report whose `result` includes a summary
of the effective ruleset information, and attaches the full dump as `effective-rules.yaml`.

## Task data

The `data` document is compatible with the `rules` subset of an analysis profile; run
through the same profile resolver the analysis addon uses.

```yaml
profile:
  id: 123
```

For convenience, the UI is expected to pass the profile ID instead of re-constructing
profile fields. This keeps the task bound to the profile (instead of to a stale copy)
and lets profile updates affect subsequent dry runs.

## Report

A dry-run task reports the same lifecycle events as analysis tasks. The terminal report
`result` contains a compact summary (not the rule dump):

```yaml
profile:
  id: 123 # profile id
  name: "..."
labels:
  included: []
  excluded: []
selector: "..." # analyzer-lsp label selector
rulesetCount: 4 # rulesets with at least one effective rule
ruleCount: 1032 # total effective rules across those rulesets
```

The full dump is attached as `effective-rules.yaml` to the task report; the UI can fetch
it through the task attachments API (`GET /tasks/{id}/attached`). The YAML has this
shape:

```yaml
profile:
  id: 123
  name: "..."
labels:
  included: []
  excluded: []
selector: "..." # analyzer-lsp label selector
rulesets:
  - dir: /tmp/.../rules/rulesets/7/rules
    name: quarkus/springboot
    source: ruleset # ruleset | repository | files
    labels: [konveyor.io/include=always] # labels union from the ruleset.yaml and rules
    rules:
      - ruleset: quarkus/springboot
        dir: /tmp/.../rules/rulesets/7/rules
        ruleID: ee-to-quarkus-00000
        labels: [konveyor.io/target=quarkus]
        message: Stateless EJBs can be converted ...
skipped:
  - dir: /tmp/.../rules/rulesets/13/rules
    name: some-ruleset
    reason: no rules matched selector or providers # or a parse error message
```

`skipped` records whole rulesets that were fetched but produced no runnable rules after
selector evaluation and provider-condition filtering (or that failed to parse). Per-rule
selector drops are applied inside the parser and are not individually reported.

## Scope

The dry run assumes every registered provider is available and accepted. Application tags
and platform/advisor tags therefore do not affect the effective rule list. In a real
analysis, hub extension selector rules restrict provider attachment by application tag; if
those restrict rules were enforced for dry runs, the result would vary by application.

Ruleset and rule filtering is unchanged: ruleset selection, profile-level includes and
excludes, target labels and target `choice` selections, repository and dependency
rulesets, upload-only rules, and `konveyor.io/include=always` fully apply.

## Validation

The seed rulesets under `tackle2-seed` should resolve through the analyzer selector using
the same labels Tackle2 Profiles and Targets produce. The unit test coverage for the
selector lives in the Addon (`tackle2-addon-analyzer`) package `cmd`, with fixture rules
covering target includes, version ranges, ruleset ``labels:``, include=always, and empty
rulesets after filtering.

The target `OpenJDK` with selection `OpenJDK 17` resolves to
`konveyor.io/target=openjdk17` in the profile selector, independent of repository or
source changes in the application under analysis.
