---------------------------- MODULE Core ----------------------------
\* Formal model of Hardvoxel's core design constraints and inclusion
\* gate from CORE.md.
\*
\* The model classifies a finite set of candidate features as undecided,
\* core, or outside. A feature may enter the core only when it satisfies
\* every inclusion criterion:
\*
\*   1. it protects a required core invariant,
\*   2. it cannot be safely composed from public primitives,
\*   3. it requires atomic coupling with core state,
\*   4. its lifecycle is bounded and recoverable,
\*   5. it preserves the trust boundary.
\*
\* A complete design must cover every required invariant, remain minimal
\* (no core feature can be removed while still covering the required
\* invariants), and keep optional workflows outside the core.
\*
\* GateCheck, MinimalityGuard, and CoverageGuard are necessity toggles.
\* Disabling each one is expected to violate a specific design invariant.
EXTENDS Naturals, FiniteSets, TLC

CONSTANTS
  GateCheck,        \* "on" or "off": enforce the core inclusion gate
  MinimalityGuard,  \* "on" or "off": admit only features still needed
  CoverageGuard     \* "on" or "off": keep required invariants coverable

FeatureNames ==
  {
    "health_gate", "route_switch", "domain_guard", "deployment_snapshots",
    "secret_versions", "sqlite_state", "file_state", "installer_transaction",
    "scoped_auth", "previews", "observability", "scheduled_backup"
  }

Requirements ==
  {
    "deploy_safety", "route_ownership", "rollback", "secret_pinning",
    "state_recovery", "host_safety", "access_boundary"
  }

OptionalFeatures == {"previews", "observability", "scheduled_backup"}

\* Each feature's inclusion facts. A feature passes the strict gate only
\* when it protects an invariant, cannot be composed externally, requires
\* atomic core coupling, has a bounded lifecycle, and preserves trust.
Meta(f) ==
  CASE f = "health_gate" ->
         [protects |-> {"deploy_safety"},
          externallyComposable |-> FALSE,
          needsAtomicCoupling |-> TRUE,
          boundedLifecycle |-> TRUE,
          preservesTrustBoundary |-> TRUE]
    [] f = "route_switch" ->
         [protects |-> {"deploy_safety"},
          externallyComposable |-> FALSE,
          needsAtomicCoupling |-> TRUE,
          boundedLifecycle |-> TRUE,
          preservesTrustBoundary |-> TRUE]
    [] f = "domain_guard" ->
         [protects |-> {"route_ownership"},
          externallyComposable |-> FALSE,
          needsAtomicCoupling |-> TRUE,
          boundedLifecycle |-> TRUE,
          preservesTrustBoundary |-> TRUE]
    [] f = "deployment_snapshots" ->
         [protects |-> {"rollback"},
          externallyComposable |-> FALSE,
          needsAtomicCoupling |-> TRUE,
          boundedLifecycle |-> TRUE,
          preservesTrustBoundary |-> TRUE]
    [] f = "secret_versions" ->
         [protects |-> {"secret_pinning"},
          externallyComposable |-> FALSE,
          needsAtomicCoupling |-> TRUE,
          boundedLifecycle |-> TRUE,
          preservesTrustBoundary |-> TRUE]
    [] f = "sqlite_state" ->
         [protects |-> {"state_recovery"},
          externallyComposable |-> FALSE,
          needsAtomicCoupling |-> TRUE,
          boundedLifecycle |-> TRUE,
          preservesTrustBoundary |-> TRUE]
    [] f = "file_state" ->
         [protects |-> {"state_recovery"},
          externallyComposable |-> FALSE,
          needsAtomicCoupling |-> TRUE,
          boundedLifecycle |-> TRUE,
          preservesTrustBoundary |-> TRUE]
    [] f = "installer_transaction" ->
         [protects |-> {"host_safety"},
          externallyComposable |-> FALSE,
          needsAtomicCoupling |-> TRUE,
          boundedLifecycle |-> TRUE,
          preservesTrustBoundary |-> TRUE]
    [] f = "scoped_auth" ->
         [protects |-> {"access_boundary"},
          externallyComposable |-> FALSE,
          needsAtomicCoupling |-> TRUE,
          boundedLifecycle |-> TRUE,
          preservesTrustBoundary |-> TRUE]
    [] f = "previews" ->
         [protects |-> {},
          externallyComposable |-> TRUE,
          needsAtomicCoupling |-> FALSE,
          boundedLifecycle |-> FALSE,
          preservesTrustBoundary |-> TRUE]
    [] f = "observability" ->
         [protects |-> {},
          externallyComposable |-> TRUE,
          needsAtomicCoupling |-> FALSE,
          boundedLifecycle |-> TRUE,
          preservesTrustBoundary |-> TRUE]
    [] f = "scheduled_backup" ->
         [protects |-> {},
          externallyComposable |-> TRUE,
          needsAtomicCoupling |-> FALSE,
          boundedLifecycle |-> FALSE,
          preservesTrustBoundary |-> TRUE]

\* A requirement may be satisfied by any one provider group; every feature
\* in the chosen group must be in the core. This represents both required
\* combinations (health gate + route switch) and alternative mechanisms
\* (SQLite or a hypothetical atomic file store for state recovery).
ProviderGroups(r) ==
  CASE r = "deploy_safety" -> {{"health_gate", "route_switch"}}
    [] r = "route_ownership" -> {{"domain_guard"}}
    [] r = "rollback" -> {{"deployment_snapshots"}}
    [] r = "secret_pinning" -> {{"secret_versions"}}
    [] r = "state_recovery" -> {{"sqlite_state"}, {"file_state"}}
    [] r = "host_safety" -> {{"installer_transaction"}}
    [] r = "access_boundary" -> {{"scoped_auth"}}

Admissible(f) ==
  LET m == Meta(f) IN
  /\ m.protects /= {}
  /\ ~m.externallyComposable
  /\ m.needsAtomicCoupling
  /\ m.boundedLifecycle
  /\ m.preservesTrustBoundary

Gate(f) ==
  IF GateCheck = "on" THEN Admissible(f) ELSE TRUE

SetWithout(S, x) == {e \in S : e /= x}

VARIABLES
  decision          \* [FeatureNames -> {"undecided", "core", "outside"}]

vars == <<decision>>

CoreOf(d) == {f \in FeatureNames : d[f] = "core"}
UndecidedOf(d) == {f \in FeatureNames : d[f] = "undecided"}
Complete(d) == UndecidedOf(d) = {}

Satisfies(r, core) ==
  \E group \in ProviderGroups(r) : group \subseteq core

CoversRequired(core) ==
  \A r \in Requirements : Satisfies(r, core)

CoveredRequirements(core) ==
  {r \in Requirements : Satisfies(r, core)}

Irredundant(core) ==
  \A f \in core : CoveredRequirements(core \ {f}) /= CoveredRequirements(core)

\* While a design is being decided, a feature is still needed only if it
\* belongs to a provider group for an invariant not yet covered.
NeededForUnsatisfied(f, core) ==
  \E r \in Requirements :
    /\ ~Satisfies(r, core)
    /\ \E group \in ProviderGroups(r) : f \in group

\* Adding a feature that only claims an already-satisfied requirement would
\* add a duplicate mechanism. Features that claim no required invariant are
\* left to the inclusion gate; minimality does not duplicate criterion 1.
ClaimsSatisfiedRequirement(f, core) ==
  \E r \in Requirements :
    /\ Satisfies(r, core)
    /\ \E group \in ProviderGroups(r) : f \in group

MinimalityOK(f, core) ==
  ~ClaimsSatisfiedRequirement(f, core) \/ NeededForUnsatisfied(f, core)

\* After excluding a feature, every requirement must still have at least one
\* provider group among the current core plus the remaining undecided set.
CanStillCover(d, f) ==
  LET remaining == CoreOf(d) \cup SetWithout(UndecidedOf(d), f)
  IN \A r \in Requirements :
       \E group \in ProviderGroups(r) : group \subseteq remaining

Init ==
  decision = [f \in FeatureNames |-> "undecided"]

Admit(f) ==
  /\ decision[f] = "undecided"
  /\ Gate(f)
  /\ (MinimalityGuard = "off"
      \/ MinimalityOK(f, CoreOf(decision)))
  /\ decision' = [decision EXCEPT ![f] = "core"]

Exclude(f) ==
  /\ decision[f] = "undecided"
  /\ (CoverageGuard = "off" \/ CanStillCover(decision, f))
  /\ decision' = [decision EXCEPT ![f] = "outside"]

Done ==
  /\ Complete(decision)
  /\ UNCHANGED decision

Next ==
  \/ \E f \in FeatureNames : Admit(f)
  \/ \E f \in FeatureNames : Exclude(f)
  \/ Done

Spec == Init /\ [][Next]_decision

\* Every undecided feature eventually receives a decision.
Fairness ==
  \A f \in FeatureNames : WF_decision(Admit(f) \/ Exclude(f))

FairSpec == Spec /\ Fairness

\* ----------------------------------------------------------------------
\* Design invariants and liveness property
\* ----------------------------------------------------------------------

TypeOK ==
  decision \in [FeatureNames -> {"undecided", "core", "outside"}]

\* The inclusion gate is never bypassed for a core feature.
OnlyAdmissibleCore ==
  \A f \in CoreOf(decision) : Admissible(f)

\* Optional workflows never enter the core.
OptionalNeverCore ==
  \A f \in OptionalFeatures : decision[f] /= "core"

\* Every required invariant can still be covered by the current core plus
\* undecided candidates. Excluding a feature must not make the design
\* impossible to complete.
CoverageFeasible ==
  \A r \in Requirements :
    \E group \in ProviderGroups(r) :
      group \subseteq (CoreOf(decision) \cup UndecidedOf(decision))

\* The minimality guard rejects a second alternative mechanism for the same
\* requirement. SQLite is the chosen `sqlite_state`; `file_state` is the
\* representative alternative that must not be admitted alongside it.
NoDuplicateAlternative ==
  ~ (("sqlite_state" \in CoreOf(decision)) /\ ("file_state" \in CoreOf(decision)))

\* A finished design covers all requirements and is irredundant: removing
\* any core feature would lose at least one covered requirement.
CompleteCoreMinimal ==
  Complete(decision) =>
    /\ CoversRequired(CoreOf(decision))
    /\ Irredundant(CoreOf(decision))

\* A finished design has the expected shape: all core contract features,
\* exactly one of the two alternative state mechanisms, and no optional
\* workflows in the core.
ExpectedCoreShape(core) ==
  /\ "health_gate" \in core
  /\ "route_switch" \in core
  /\ "domain_guard" \in core
  /\ "deployment_snapshots" \in core
  /\ "secret_versions" \in core
  /\ "installer_transaction" \in core
  /\ "scoped_auth" \in core
  /\ ("sqlite_state" \in core) /= ("file_state" \in core)
  /\ \A f \in OptionalFeatures : f \notin core

CompleteDesignShape ==
  Complete(decision) => ExpectedCoreShape(CoreOf(decision))

\* Under fairness, every candidate is eventually classified.
Completion ==
  <>[](Complete(decision))

=============================================================================
