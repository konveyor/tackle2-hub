# Targets, RuleSets and Rules

How Targets (seeded vs custom) relate to other entities in the system, their base attributes, and how they are used to scope an analysis.

## What a Target is

A **Target** is a named migration goal ("migrate to JBoss EAP 8", "containerize for Kubernetes", "upgrade to Spring Boot 3") that the user selects to scope an analysis. It is an **analysis rule selector**, not an execution plan. Internally it is `model.Target` (`internal/migration/v24/model/analysis.go`), exposed as `api.Target` (`shared/api/ruleset.go`), served at `/targets` (`internal/api/target.go`).

**Base attributes** (model):

| Field | Notes |
|---|---|
| `UUID *string` | set → **builtin/seeded**; nil → **custom** (`Target.Builtin()`: `UUID != nil`) |
| `Name` | unique, not null |
| `Description` | |
| `Provider` | e.g. `Java`, `nodejs`, `C#`, `Go` — loose tech grouping, not enforced |
| `Choice bool` | true → target has alternative sub-selections (e.g. "OpenJDK" offers 11/17/21/25) |
| `Labels []TargetLabel` (JSON) | list of `{name, label}`; `label` is a Konveyor selector label like `konveyor.io/target=eap8` |
| `ImageID` / `Image *File` | icon file |
| `RuleSetID *uint` / `RuleSet *RuleSet` | optional dedicated ruleset (typical for **custom** targets) |

`TargetSelection{ID, Label}` and `AnalysisProfile.Selections` record which sub-label of a `Choice` target the user picked (stored as JSON on the profile, not an FK table).

**Seeded vs custom:**

- Seeded from `tackle2-seed` (`resources/targets.yaml`, vendored at `.run/seed-main/resources/targets.yaml`) via `internal/seed/Target`. Seed applies by UUID, renames collisions (`name (n)`), deletes seeded targets no longer present in the seed file, and merges a user-customizable ID ordering into the `ui.target.order` setting. Seeded targets carry no RuleSet (`RuleSetID` nil).
- Custom targets are created via `POST /targets`; the handler creates/owns a backing **RuleSet** named `__Target(<name>)-<uuid>` from the supplied `ruleset` payload and sets `RuleSetID`. Custom targets and their rulesets are user-modifiable/deletable; builtins return `403` on update/delete.

## Related entities

```mermaid
flowchart LR
  subgraph Hub
    T[Target<br/>seeded or custom] -->|optional RuleSetID| RS[RuleSet]
    RS --> R[Rule<br/>name/desc/labels] --> F[File<br/>rule YAML]
    RS -.dependsOn m2m.-> RS2[RuleSet dependencies]
    AP[AnalysisProfile] -->|many2many analysisProfileTargets| T
    AP --> SEL[Selections JSON<br/>target ID -> chosen label]
    AP --> LBL[Labels Include/Exclude]
    TP[TargetProfile] -->|belongs to| ARCH[Archetype] -.optional refs.-> AP
  end
  RS -->|consumed by| ANA[analyzer / analyzer-lsp]
```

- **RuleSet** — a bundle of rules with `UUID` (builtin if set), `Name` (unique), `Description`, `Repository` (optional remote SCM + `Identity`), `DependsOn []RuleSet` (m2m, cycle-checked in `BeforeUpdate`), and `Rules`. Builtin rulesets are seeded from `rulesets.yaml` + `rulesets/<dir>/*.windup.yaml` (labels embedded per rule, ruleset-level labels unioned in). Stored rules reference a `File` (copied into hub storage). RuleSets are selected for analysis two ways: explicitly via profile target → (custom) ruleset, or **by label matching** (see below).
- **Rule** — one rule file inside a ruleset: `Name`, `Description`, `Labels []string`, `FileID`. Rule labels are `konveyor.io/source=...`, `konveyor.io/target=...`, etc.; this is what the analyzer's label selector matches on.
- **TargetLabel vs Rule labels** — a Target's `Labels` are the *selector expressions* the target contributes to the analysis (e.g. target "OpenJDK 17" → `konveyor.io/target=openjdk17`). Rule labels are the labels on individual rules. RuleSets get **matched by rule labels**, and rules get **filtered by the same selector**.
- **AnalysisProfile** — named bundle of analysis prefs: `WithDeps`, `WithKnownLibs`, `Packages`/`Labels` (include/exclude lists), `Files` (extra rule files), `Repository` (custom rules repo), `Identity`, and `Targets` (m2m `analysisProfileTargets`) + `Selections`.
- **TargetProfile** — different thing despite the name: an archetype's *generator/analysis mapping* (archetype → named generators + optional `AnalysisProfileID`). Used to resolve which analysis profile applies to an application via its archetypes (`AppProfileList`). Not the same as a Target.
- **Tags / TagCategory** — orthogonal taxonomy for applications/archetypes; unrelated to rule labels.

## How targets are used (high-level workflow)

1. **Seed** — hub seeds builtin targets and rulesets; UI lists targets in the seeded/user-merged order (`ui.target.order`).
2. **Author profiles** — user creates an **AnalysisProfile**: picks targets (and, for `Choice` targets, a selection such as `konveyor.io/target=openjdk17`), plus include/exclude labels, packages, extra files, or a custom repository. For a **custom** target, the embedded ruleset comes along with it.
3. **Attach to app** — either directly in the analysis task, or via archetype → TargetProfile → AnalysisProfile resolution (`GET /applications/{id}/analysis/profiles`).
4. **Run analysis** — the analyzer addon (`tackle2-addon-analyzer`, external repo) receives the profile ID, fetches the profile (`addon.AnalysisProfile.Get`), then in `Rules.With`:
   - for each target ref: `addon.Target.Get(id)`; if `target.Choice` → append the chosen `ref.Selection` to `Labels.Included`; else append **all** of the target's labels;
   - appends `profile.Rules.Labels.Included` / `Excluded`.
5. **Ruleset resolution** — addon lists **all** hub rulesets and label-matches them against the included labels (`konveyor.io/target=x || ...`) via `analyzer-lsp`'s `labels.NewLabelSelector` on the union of rule labels (`ruleSetLabels.GetLabels`). It fetches those rulesets + their `DependsOn` closure + any file rules, and builds a label selector string for the analyzer (`RuleSelector.String()`: `(source-match || target-match || other) && !(excluded)`), plus rewrites each fetched `ruleset.yaml` to `labels: [konveyor.io/include=always]` so the included rulesets are not further filtered out.
6. **Analyze & report** — `analyzer-lsp` runs with the file/ruleset dirs and the selector; insights are uploaded as an Analysis report; facts and tags are set on the application.

The hub's `GET /analysis/profiles/{id}/bundle` endpoint (`ApBundle`) builds the same content server-side as a tarball (`profile.yaml` + custom target rulesets + repository + files, with target labels expanded into `Labels.Included`); the newer addon flow instead fetches profile/targets/rulesets via the API — the bundle path is the offline/legacy delivery mechanism.

## How the analyzer gets its rules (flow)

Two delivery paths exist. The current analyzer addon (`tackle2-addon-analyzer`) resolves everything **live through the hub API** at run time. The hub's `GET /analysis/profiles/{id}/bundle` endpoint instead builds a **self-contained tarball** of the same content (`profile.yaml` + rule files) and is the older/offline hand-off. Both converge on the same analyzer-lsp label-selection semantics.

### API-driven flow (current addon)

```mermaid
sequenceDiagram
    participant U as User / UI
    participant H as Hub API
    participant A as Analyzer addon
    participant L as analyzer-lsp
    participant R as Git remote (optional)

    U->>H: create/update AnalysisProfile<br/>(targets + selections + labels + files + repo)
    U->>H: create analysis task
    H->>A: task (profile id, source, app)
    A->>H: GET /analysis/profiles/{id}
    H-->>A: profile (mode, scope, rules:<br/>targets, labels, files, repository, identity)

    loop for each target ref in profile.rules.targets
        A->>H: GET /targets/{id}
        H-->>A: target {choice, labels[], ruleset?}
        Note over A: Choice target -> append ref.Selection<br/>else append ALL target labels<br/>into Labels.Included
    end
    A->>A: Included += profile.rules.labels.included<br/>Excluded = profile.rules.labels.excluded

    A->>H: GET /files/{id} (profile.rules.files)
    A->>R: clone profile.rules.repository<br/>(if set; identity from hub, decrypted)

    Note over A: ruleset resolution by label
    A->>H: GET /rulesets (list ALL)
    A->>A: selectedRuleSets(): keep rulesets whose<br/>union of rule labels matches<br/>"konveyor.io/target=x || ..."
    A->>H: for each matched + DependsOn closure:<br/>GET /rulesets/{id} + GET /files/{rule.FileID}
    A->>R: clone ruleset.repository (if set)<br/>(addRuleSetRepository)
    A->>A: for each rule dir missing ruleset.yaml, create one<br/>(ensureRuleSet; analyzer-lsp requires it)
    A->>A: rewrite every ruleset.yaml found in rule dirs to<br/>labels: [konveyor.io/include=always]<br/>(injectAlways; uploaded dirs and git clones)
    A->>L: run with dirs:<br/>rules (hub db rule files),<br/>cloned repo paths, uploaded files
    L->>L: per rule: match selector against<br/>ruleset.Labels ∪ rule.Labels
    L-->>A: insights + deps
    A->>H: PUT /applications/{id}/analysis (report) + facts/tags
```

### Bundle flow (`ApBundle`, `internal/api/profile.go`)

`GET /analysis/profiles/{id}/bundle` builds the same thing server-side:

1. `profile.yaml` — the profile, with `rules.labels.included` **expanded** to the union of (a) the profile's included labels and (b) the labels of every target in the profile (`expandIncluded`). Note the expansion is selection-agnostic: for a `Choice` target it adds *all* of the target's labels, not just the chosen one. (`ApTargetRef.Selection` is `yaml:"-"`, so selections do not appear in `profile.yaml`; they only round-trip via the JSON API and the profile's `Selections` field.)
2. **Custom (non-builtin) targets with a ruleset** — their rule files are copied in, and if the ruleset has a `repository` it is cloned into the bundle too (`addTargets` → `addRuleSet` → `addRuleSetRepository`). Builtin targets contribute no files; they are expected to be label-matched against seeded rulesets downstream.
3. Profile `repository` and `files` are copied as well.

The bundle consumer (older Windup-based flows) reads `profile.yaml` and the packaged rule dirs directly — no hub API calls at analysis time.

### Where repositories and custom targets come in

There are three distinct "remote/custom" sources of rules, and they traverse the two paths differently:

| Source | Hub stores | API-driven addon | Bundle |
|---|---|---|---|
| Seeded builtin rulesets (from `tackle2-seed`) | ruleset + rules + rule file **content** (copied into hub storage) | fetched via `/rulesets` + `/files/{id}`; matched by **labels** | already in DB; included via target labels → expandIncluded |
| Custom target's own ruleset (`__Target(name)-<uuid>`, created by `POST /targets`) | ruleset + rules + file content | **not** fetched through the `RuleSetID` link. Discovered by **label match** in `selectedRuleSets()` (requires the rules to carry matching labels). Install-specific gotcha: if the rules carry no labels matching the target's, the ruleset will not be picked up | embedded explicitly via `addTargets()` regardless of labels |
| Repository-backed rules (profile `rules.repository`, or a ruleset's `repository`, e.g. `github.com/konveyor/rulesets`) | only the repo pointer (+ identity ref); not the rule content | cloned at run time by the addon (`addRepository` / `addRuleSetRepository`); `ruleset.yaml` rewritten to `konveyor.io/include=always` so its rules bypass the label selector | cloned server-side into the tarball (`addRepository`) |

So: **custom targets work through labels in the API-driven flow, and through the explicit `RuleSetID` in the bundle flow.** A custom target whose rules carry no matching labels will silently match nothing in the addon path.

### How labels are passed around and applied

| Label | Created by | Consumed by | Purpose |
|---|---|---|---|
| Target `labels` (e.g. `konveyor.io/target=eap8`) | seed file / `POST /targets` | addon `Rules.With` → `Labels.Included` | declare which rules the target wants |
| Profile `rules.labels.included/excluded` | user on the profile | addon `Rules.With` | extra include/exclude on top of target labels |
| Target `Selection` (Choice targets) | profile (`ApTargetRef.Selection`) | addon: replaces "all target labels" with the single chosen label | "OpenJDK 17" only, not 11/21/25 |
| Included label expression | addon (`selectedRuleSets`) | hub ruleset list | `konveyor.io/target=a || konveyor.io/target=b || ...` — matches a ruleset if **any** of its rules' labels match |
| Analyzer selector | addon `RuleSelector.String()` | analyzer-lsp `labels.NewLabelSelector` | final boolean: `(other… || (source… && target…)) && !(excluded…)` — `source`/`target` namespaced labels are ANDed as two groups; other labels OR'd; everything excluded is negated |
| Rule labels | rule YAML (`labels:`) + ruleset-level labels (unioned by seed) | analyzer-lsp per rule | decide whether the rule runs |
| `konveyor.io/include=always` / `never` | injected by addon into `ruleset.yaml` of every rule dir carrying one, or authored by ruleset author | analyzer-lsp (`RuleIncludeLabel`, highest precedence) | force-include/exclude a whole ruleset regardless of selector |
| `konveyor.io/source=…` | seed/rule author | analyzer selector `source` group | restrict by source technology |

Application points, in order:

1. **Ruleset matching** (addon): `include` expression is OR-ed over included labels; a ruleset qualifies if the union of its rules' labels matches. This decides *which rulesets are downloaded*.
2. **Rule filtering** (analyzer-lsp): for each rule, the selector is matched against `ruleset.Labels ∪ rule.Labels`. This decides *which rules actually run*. A ruleset whose rules all fail is dropped entirely (`ruleSet does not have any rules that match selector`).
3. **Override** (analyzer-lsp): `konveyor.io/include=always` on the ruleset's `ruleset.yaml` wins over everything; `never` blocks even selector matches.


## Key rules of thumb

- **Builtin target** = seeded (`UUID` set), labels point at upstream ruleset labels, usually no attached ruleset — value comes from label-matching seeded rulesets.
- **Custom target** = user-created, `Custom: true` in the API, owns its `RuleSet` inline; deletable, and the hub creates/deletes the backing `__Target(...)` ruleset with it.
- **`Choice`** only changes how selection works (one chosen label vs all labels); it does not affect storage.
- Targets never execute anything; they are pure label selectors feeding ruleset matching + the analyzer's label selector.
- `TargetProfile` ≠ `Target`: the former wires archetypes to generators/analysis profiles; the latter is an analysis selector.

## Sources

- `internal/migration/v24/model/analysis.go` — `Target`, `RuleSet`, `Rule`, `TargetLabel`, `TargetSelection`, `AnalysisProfile`
- `internal/migration/v24/model/application.go` — `TargetProfile`, `Archetype`
- `shared/api/ruleset.go`, `shared/api/analysis.go` — REST resources
- `internal/api/target.go`, `internal/api/ruleset.go`, `internal/api/profile.go`, `internal/api/archetype.go` — handlers (CRUD, bundle build, profile resolution)
- `internal/seed/target.go`, `internal/seed/ruleset.go` — seeding
- `.run/seed-main/resources/targets.yaml`, `rulesets.yaml` — seed data
- `konveyor/tackle2-addon-analyzer` (`cmd/main.go`, `cmd/rules.go`) — addon-side consumption
- `konveyor/analyzer-lsp` (`parser/rule_parser.go`, `engine/labels/labels.go`) — rule loading and label selection

See also: [Effective Rules Dry Run](dry-run.md).
