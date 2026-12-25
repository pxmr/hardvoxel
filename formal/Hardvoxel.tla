---------------------------- MODULE Hardvoxel ----------------------------
\* Abstract model of Hardvoxel's deploy, rollback, routing, and crash
\* recovery protocol.
\*
\* The model abstracts away image versions/pulls, secrets, health-check probe
\* timing, pruning, and domain conflicts. Each project has the same finite set
\* of services, each with its own route; deployment IDs are drawn from a finite
\* set. A deployment prepares all services before switching any route.
\*
\* External operations are not atomic across the runtime, SQLite, and Caddy.
\* Every step that touches one of those systems is a separate action, and a
\* crash may happen between any two actions.
EXTENDS Naturals, FiniteSets, TLC

CONSTANTS
  Projs,        \* set of projects
  DepIds,       \* finite set of deployment IDs
  Services,     \* set of services in each project
  Strategy      \* "rolling" or "recreate"

None == "none"

Statuses == {"none", "pending", "running", "succeeded", "failed", "pruned"}
Stages == {"none", "preparing", "ready", "routed", "cleanup"}
ContainerStates == {"none", "running", "stopped"}

VARIABLES
  depStatus,    \* [DepIds -> Statuses]
  depOwner,     \* [DepIds -> Projs \cup {None}]
  depStage,     \* [DepIds -> Stages]: in-flight deploy/cleanup stage
  prepared,     \* [DepIds -> SUBSET Services]: services with new containers
  current,      \* [Projs -> DepIds \cup {None}] current_deployment_id
  stopped,      \* [Projs -> BOOLEAN] stopped_at IS NOT NULL
  containers,   \* [DepIds -> [Services -> ContainerStates]]
  route,        \* [Projs -> [Services -> DepIds \cup {None}]]
  daemonUp,     \* BOOLEAN
  recovered,    \* BOOLEAN: startup Recover has run since the last crash
  servedBefore  \* [Projs -> BOOLEAN]: project served and has not been Downed

vars == <<depStatus, depOwner, depStage, prepared, current, stopped, containers,
          route, daemonUp, recovered, servedBefore>>

Active(d) == depStatus[d] \in {"pending", "running"}
ActivesOf(p) == {d \in DepIds : depOwner[d] = p /\ Active(d)}
NoActive(p) == ActivesOf(p) = {}
CleanupPending(p) == \E d \in DepIds : depOwner[d] = p /\ depStage[d] = "cleanup"
Unused == {d \in DepIds : depStatus[d] = "none"}
AnyActive == \E d \in DepIds : Active(d)
RouteLocked == \E d \in DepIds : depStage[d] = "routed"
Serving == daemonUp /\ recovered

CtrS(ctrs, d, s) == IF d = None THEN "none" ELSE ctrs[d][s]

\* Route computed by collectRoutes/ComputeRoutes from state and running
\* containers, without an override for an in-flight deployment.
StateRoute(p, s, ctrs) ==
  IF stopped[p] THEN None
  ELSE IF current[p] /= None /\ CtrS(ctrs, current[p], s) = "running"
    THEN current[p]
  ELSE None

StateRoutes(ctrs) ==
  [p \in Projs |-> [s \in Services |-> StateRoute(p, s, ctrs)]]

SwitchRoutes(p, d, ctrs) ==
  [q \in Projs |->
    [s \in Services |->
      IF q = p /\ ~stopped[p] THEN d ELSE StateRoute(q, s, ctrs)]]

RemoveDeploymentContainers(ctrs, d) ==
  [ctrs EXCEPT ![d] = [s \in Services |-> "none"]]

RemoveOtherProjectContainers(ctrs, p, keep) ==
  [x \in DepIds |->
    IF depOwner[x] = p /\ x /= keep
    THEN [s \in Services |-> "none"]
    ELSE ctrs[x]]

SetProjectContainers(ctrs, p, value) ==
  [x \in DepIds |->
    IF depOwner[x] = p THEN [s \in Services |-> value] ELSE ctrs[x]]

StopProjectContainers(ctrs, p) ==
  [x \in DepIds |->
    IF depOwner[x] = p
    THEN [s \in Services |->
           IF ctrs[x][s] = "none" THEN "none" ELSE "stopped"]
    ELSE ctrs[x]]

RestoreOldContainers(ctrs, d, p) ==
  LET old == current[p]
  IN [x \in DepIds |->
       [s \in Services |->
         IF x = d THEN "none"
         ELSE IF x = old /\ old /= None /\ ctrs[old][s] = "stopped"
           THEN "running"
         ELSE ctrs[x][s]]]

\* Deployment IDs are interchangeable in this model.
Symmetry == Permutations(DepIds)

\* ----------------------------------------------------------------------
\* Initial state
\* ----------------------------------------------------------------------

Init ==
  /\ depStatus = [d \in DepIds |-> "none"]
  /\ depOwner = [d \in DepIds |-> None]
  /\ depStage = [d \in DepIds |-> "none"]
  /\ prepared = [d \in DepIds |-> {}]
  /\ current = [p \in Projs |-> None]
  /\ stopped = [p \in Projs |-> FALSE]
  /\ containers = [d \in DepIds |-> [s \in Services |-> "none"]]
  /\ route = [p \in Projs |-> [s \in Services |-> None]]
  /\ daemonUp = TRUE
  /\ recovered = TRUE
  /\ servedBefore = [p \in Projs |-> FALSE]

\* ----------------------------------------------------------------------
\* API and deploy lifecycle
\* ----------------------------------------------------------------------

\* ApplyProject: upsert the desired spec and create a pending deployment.
\* ensureNoActiveDeployment rejects a second active deployment per project.
\* The project is un-stopped at creation time, before the deploy succeeds.
Apply(p, d) ==
  /\ Serving
  /\ NoActive(p)
  /\ depStatus[d] = "none"
  /\ depStatus' = [depStatus EXCEPT ![d] = "pending"]
  /\ depOwner' = [depOwner EXCEPT ![d] = p]
  /\ depStage' = [depStage EXCEPT ![d] = "none"]
  /\ prepared' = [prepared EXCEPT ![d] = {}]
  /\ stopped' = [stopped EXCEPT ![p] = FALSE]
  /\ UNCHANGED <<current, containers, route, daemonUp, recovered, servedBefore>>

\* CreateDeployment for rollback: creates a new deployment from a succeeded
\* snapshot without changing the desired spec; like ApplyProject it clears
\* stopped_at so a rollback can bring a stopped project back.
Rollback(p, src, d) ==
  /\ Serving
  /\ NoActive(p)
  /\ depOwner[src] = p
  /\ depStatus[src] = "succeeded"
  /\ depStatus[d] = "none"
  /\ depStatus' = [depStatus EXCEPT ![d] = "pending"]
  /\ depOwner' = [depOwner EXCEPT ![d] = p]
  /\ depStage' = [depStage EXCEPT ![d] = "none"]
  /\ prepared' = [prepared EXCEPT ![d] = {}]
  /\ stopped' = [stopped EXCEPT ![p] = FALSE]
  /\ UNCHANGED <<current, containers, route, daemonUp, recovered, servedBefore>>

\* Deploy starts: UpdateDeployment(pending -> running). The per-project lock
\* makes a pending deploy wait until post-commit cleanup of the previous
\* deploy has finished.
StartDeploy(d) ==
  /\ Serving
  /\ depStatus[d] = "pending"
  /\ ~CleanupPending(depOwner[d])
  /\ depStatus' = [depStatus EXCEPT ![d] = "running"]
  /\ depStage' = [depStage EXCEPT ![d] = "preparing"]
  /\ prepared' = [prepared EXCEPT ![d] = {}]
  /\ UNCHANGED <<depOwner, current, stopped, containers, route, daemonUp,
                 recovered, servedBefore>>

\* Recreate strategy stops the old container for a service before creating the
\* new one so published ports or volumes do not conflict.
StopOldForRecreate(d, s) ==
  LET p == depOwner[d]
      old == current[p]
  IN /\ Serving
     /\ Strategy = "recreate"
     /\ depStatus[d] = "running"
     /\ depStage[d] = "preparing"
     /\ s \notin prepared[d]
     /\ old /= None
     /\ CtrS(containers, old, s) = "running"
     /\ containers' =
          [containers EXCEPT ![old] = [containers[old] EXCEPT ![s] = "stopped"]]
     /\ UNCHANGED <<depStatus, depOwner, depStage, prepared, current, stopped,
                    route, daemonUp, recovered, servedBefore>>

\* Pull/create/start/health succeeds for one service. All services must be
\* prepared before the route switch; the last one moves the stage to ready.
Prepare(d, s) ==
  LET p == depOwner[d]
      old == current[p]
      nextPrepared == prepared[d] \cup {s}
  IN /\ Serving
     /\ depStatus[d] = "running"
     /\ depStage[d] = "preparing"
     /\ s \notin prepared[d]
     /\ (Strategy /= "recreate"
         \/ old = None
         \/ CtrS(containers, old, s) /= "running")
     /\ containers' =
          [containers EXCEPT ![d] = [containers[d] EXCEPT ![s] = "running"]]
     /\ prepared' = [prepared EXCEPT ![d] = nextPrepared]
     /\ depStage' =
          [depStage EXCEPT ![d] =
            IF nextPrepared = Services THEN "ready" ELSE "preparing"]
     /\ UNCHANGED <<depStatus, depOwner, current, stopped, route, daemonUp,
                    recovered, servedBefore>>

\* fail() before SucceedDeployment: remove the new containers (including
\* partially prepared ones), restart old containers stopped by this deploy,
\* mark the deployment failed, and reconcile routes.
FailDeploy(d) ==
  LET p == depOwner[d]
      nextContainers == RestoreOldContainers(containers, d, p)
  IN /\ Serving
     /\ ~RouteLocked
     /\ depStatus[d] = "running"
     /\ depStage[d] \in {"preparing", "ready"}
     /\ containers' = nextContainers
     /\ depStatus' = [depStatus EXCEPT ![d] = "failed"]
     /\ depStage' = [depStage EXCEPT ![d] = "none"]
     /\ prepared' = [prepared EXCEPT ![d] = {}]
     /\ route' = StateRoutes(nextContainers)
     /\ UNCHANGED <<depOwner, current, stopped, daemonUp, recovered,
                    servedBefore>>

\* SetRoutes with overrides for d: Caddy gets a complete rebuilt route set
\* with every service of the project pointing at d.
SwitchRoute(d) ==
  LET p == depOwner[d]
  IN /\ Serving
     /\ ~RouteLocked
     /\ depStatus[d] = "running"
     /\ depStage[d] = "ready"
     /\ \A s \in Services : containers[d][s] = "running"
     /\ depStage' = [depStage EXCEPT ![d] = "routed"]
     /\ prepared' = [prepared EXCEPT ![d] = {}]
     /\ route' = SwitchRoutes(p, d, containers)
     /\ UNCHANGED <<depStatus, depOwner, current, stopped, containers,
                    daemonUp, recovered, servedBefore>>

\* SucceedDeployment transaction: terminal status and current pointer become
\* visible together. Old containers are still present at this point.
Commit(d) ==
  LET p == depOwner[d]
  IN /\ Serving
     /\ depStatus[d] = "running"
     /\ depStage[d] = "routed"
     /\ depStatus' = [depStatus EXCEPT ![d] = "succeeded"]
     /\ depStage' = [depStage EXCEPT ![d] = "cleanup"]
     /\ prepared' = [prepared EXCEPT ![d] = {}]
     /\ current' = [current EXCEPT ![p] = d]
     /\ stopped' = [stopped EXCEPT ![p] = FALSE]
     /\ servedBefore' = [servedBefore EXCEPT ![p] = TRUE]
     /\ UNCHANGED <<depOwner, containers, route, daemonUp, recovered>>

\* SucceedDeployment returns an error: fail() removes the new containers and
\* restores old containers, which have not been retired yet.
CommitFail(d) ==
  LET p == depOwner[d]
      nextContainers == RestoreOldContainers(containers, d, p)
  IN /\ Serving
     /\ depStatus[d] = "running"
     /\ depStage[d] = "routed"
     /\ containers' = nextContainers
     /\ depStatus' = [depStatus EXCEPT ![d] = "failed"]
     /\ depStage' = [depStage EXCEPT ![d] = "none"]
     /\ prepared' = [prepared EXCEPT ![d] = {}]
     /\ route' = StateRoutes(nextContainers)
     /\ UNCHANGED <<depOwner, current, stopped, daemonUp, recovered,
                    servedBefore>>

\* RetireOld runs after Commit: stop/remove old containers. Best-effort errors
\* are logged and ignored by the Go code; this action models successful calls.
RetireOld(d) ==
  LET p == depOwner[d]
  IN /\ Serving
     /\ depStatus[d] = "succeeded"
     /\ depStage[d] = "cleanup"
     /\ containers' = RemoveOtherProjectContainers(containers, p, d)
     /\ depStage' = [depStage EXCEPT ![d] = "none"]
     /\ prepared' = [prepared EXCEPT ![d] = {}]
     /\ UNCHANGED <<depStatus, depOwner, current, stopped, route, daemonUp,
                    recovered, servedBefore>>


\* Prune history beyond retention. The current deployment is protected and
\* cannot be pruned; only terminal deployments with no containers are eligible.
Prune(d) ==
  LET p == depOwner[d]
  IN /\ Serving
     /\ depStatus[d] \in {"succeeded", "failed"}
     /\ current[p] /= d
     /\ depStage[d] = "none"
     /\ \A s \in Services : containers[d][s] = "none"
     /\ depStatus' = [depStatus EXCEPT ![d] = "pruned"]
     /\ prepared' = [prepared EXCEPT ![d] = {}]
     /\ UNCHANGED <<depOwner, depStage, current, stopped, containers, route,
                    daemonUp, recovered, servedBefore>>

\* Rebuild the complete route set from state and running containers. This
\* models periodic/startup reconciliation when no deployment is active.
ReconcileRoutes ==
  /\ Serving
  /\ ~RouteLocked
  /\ ~AnyActive
  /\ route' = StateRoutes(containers)
  /\ UNCHANGED <<depStatus, depOwner, depStage, prepared, current, stopped,
                 containers, daemonUp, recovered, servedBefore>>

\* Stop waits for the per-project deploy lock, then stops all containers,
\* marks the project stopped, and reconciles routes.
Stop(p) ==
  /\ Serving
  /\ ~RouteLocked
  /\ NoActive(p)
  /\ ~CleanupPending(p)
  /\ containers' = StopProjectContainers(containers, p)
  /\ stopped' = [stopped EXCEPT ![p] = TRUE]
  /\ route' =
       [q \in Projs |->
         [s \in Services |->
           IF q = p THEN None ELSE StateRoute(q, s, containers')]]
  /\ UNCHANGED <<depStatus, depOwner, depStage, prepared, current, daemonUp,
                 recovered, servedBefore>>

\* Down removes containers and the network, marks the project stopped, and
\* reconciles routes.
Down(p) ==
  /\ Serving
  /\ ~RouteLocked
  /\ NoActive(p)
  /\ ~CleanupPending(p)
  /\ containers' = SetProjectContainers(containers, p, "none")
  /\ stopped' = [stopped EXCEPT ![p] = TRUE]
  /\ servedBefore' = [servedBefore EXCEPT ![p] = FALSE]
  /\ route' =
       [q \in Projs |->
         [s \in Services |->
           IF q = p THEN None ELSE StateRoute(q, s, containers')]]
  /\ UNCHANGED <<depStatus, depOwner, depStage, prepared, current, daemonUp,
                 recovered>>

\* ----------------------------------------------------------------------
\* Crash and startup recovery
\* ----------------------------------------------------------------------

\* The daemon loses in-flight goroutines. SQLite state, containers, and Caddy
\* routes persist as they were at the last completed action.
Crash ==
  /\ daemonUp
  /\ daemonUp' = FALSE
  /\ recovered' = FALSE
  /\ UNCHANGED <<depStatus, depOwner, depStage, prepared, current, stopped,
                 containers, route, servedBefore>>

\* Start: MarkInterruptedDeployments marks pending/running as failed; any
\* in-flight prepare/cleanup progress is gone.
Restart ==
  /\ ~daemonUp
  /\ daemonUp' = TRUE
  /\ depStatus' = [d \in DepIds |->
                     IF depStatus[d] \in {"pending", "running"} THEN "failed"
                     ELSE depStatus[d]]
  /\ depStage' = [d \in DepIds |-> "none"]
  /\ prepared' = [d \in DepIds |-> {}]
  /\ UNCHANGED <<depOwner, current, stopped, containers, route, recovered,
                 servedBefore>>

\* Recover: remove containers from failed deployments, then restart containers
\* of the last successful deployment for non-stopped projects, and repair routes.
Recover ==
  LET nextContainers ==
        [x \in DepIds |->
          [s \in Services |->
            IF depStatus[x] = "failed" THEN "none"
            ELSE IF (\E p \in Projs :
                       ~stopped[p] /\ current[p] = x /\ containers[x][s] = "stopped")
              THEN "running"
            ELSE containers[x][s]]]
  IN /\ daemonUp
     /\ ~recovered
     /\ recovered' = TRUE
     /\ containers' = nextContainers
     /\ route' = StateRoutes(nextContainers)
     /\ UNCHANGED <<depStatus, depOwner, depStage, prepared, current, stopped,
                    servedBefore, daemonUp>>

\* ----------------------------------------------------------------------
\* Specification
\* ----------------------------------------------------------------------

Next ==
  \/ \E p \in Projs, d \in DepIds : Apply(p, d)
  \/ \E p \in Projs, src \in DepIds, d \in DepIds : Rollback(p, src, d)
  \/ \E d \in DepIds : StartDeploy(d)
  \/ \E d \in DepIds, s \in Services : StopOldForRecreate(d, s)
  \/ \E d \in DepIds, s \in Services : Prepare(d, s)
  \/ \E d \in DepIds : FailDeploy(d)
  \/ \E d \in DepIds : SwitchRoute(d)
  \/ \E d \in DepIds : Commit(d)
  \/ \E d \in DepIds : CommitFail(d)
  \/ \E d \in DepIds : RetireOld(d)
  \/ \E d \in DepIds : Prune(d)
  \/ ReconcileRoutes
  \/ \E p \in Projs : Stop(p)
  \/ \E p \in Projs : Down(p)
  \/ Crash
  \/ Restart
  \/ Recover

Spec == Init /\ [][Next]_vars

\* Fairness for liveness checks: enabled deploy progress, cleanup, restart,
\* and recovery steps cannot be postponed forever.
ProgressFairness ==
  /\ WF_vars(Restart)
  /\ SF_vars(Recover)
  /\ \A d \in DepIds :
       /\ WF_vars(StartDeploy(d))
       /\ WF_vars(SwitchRoute(d))
       /\ WF_vars(Commit(d))
       /\ WF_vars(RetireOld(d))
       /\ \A s \in Services :
            /\ WF_vars(StopOldForRecreate(d, s))
            /\ WF_vars(Prepare(d, s))

LiveSpec == Spec /\ ProgressFairness

\* ----------------------------------------------------------------------
\* Invariants and properties
\* ----------------------------------------------------------------------

TypeOK ==
  /\ depStatus \in [DepIds -> Statuses]
  /\ depOwner \in [DepIds -> Projs \cup {None}]
  /\ depStage \in [DepIds -> Stages]
  /\ prepared \in [DepIds -> SUBSET Services]
  /\ current \in [Projs -> DepIds \cup {None}]
  /\ stopped \in [Projs -> BOOLEAN]
  /\ containers \in [DepIds -> [Services -> ContainerStates]]
  /\ route \in [Projs -> [Services -> DepIds \cup {None}]]
  /\ daemonUp \in BOOLEAN
  /\ recovered \in BOOLEAN
  /\ servedBefore \in [Projs -> BOOLEAN]

PreparedStages ==
  \A d \in DepIds :
    /\ depStage[d] = "preparing" => prepared[d] /= Services
    /\ depStage[d] = "ready" => prepared[d] = Services
    /\ depStage[d] \in {"none", "routed", "cleanup"} => prepared[d] = {}

PreparedRunning ==
  \A d \in DepIds, s \in Services :
    s \in prepared[d] => containers[d][s] = "running"


PrunedHasNoContainers ==
  \A d \in DepIds :
    depStatus[d] = "pruned" =>
      /\ depStage[d] = "none"
      /\ prepared[d] = {}
      /\ \A s \in Services : containers[d][s] = "none"

OnlyOneActivePerProject ==
  \A p \in Projs : Cardinality(ActivesOf(p)) <= 1

CurrentIsSucceeded ==
  \A p \in Projs :
    current[p] /= None => depStatus[current[p]] = "succeeded"

CurrentOwnedByProject ==
  \A p \in Projs :
    current[p] /= None => depOwner[current[p]] = p

UnusedHasNoOwner ==
  \A d \in DepIds :
    depStatus[d] = "none" =>
      /\ depOwner[d] = None
      /\ depStage[d] = "none"
      /\ prepared[d] = {}
      /\ \A s \in Services : containers[d][s] = "none"

StoppedNotRouted ==
  \A p \in Projs, s \in Services : stopped[p] => route[p][s] = None

\* After recovery, every non-stopped project that had a serving deployment
\* must still have a running container for every service of its current deployment.
RecoveredProjectServes ==
  (daemonUp /\ recovered /\ ~AnyActive) =>
    \A p \in Projs :
      IF ~stopped[p] /\ current[p] /= None /\ servedBefore[p]
      THEN \A s \in Services : CtrS(containers, current[p], s) = "running"
      ELSE TRUE

Settled(p) ==
  daemonUp /\ recovered /\ ~stopped[p] /\ current[p] /= None
  /\ NoActive(p) /\ ~CleanupPending(p)
  /\ \A s \in Services : CtrS(containers, current[p], s) = "running"

SettledRouteMatches ==
  \A p \in Projs :
    Settled(p) => \A s \in Services : route[p][s] = current[p]

\* A project's route for all services points at the same deployment; the
\* route switch is never partial.
AtomicServiceRoutes ==
  \A p \in Projs :
    \A s1, s2 \in Services :
      route[p][s1] /= None /\ route[p][s2] /= None =>
        route[p][s1] = route[p][s2]

\* Quiescent route repair: once no deploy is active and the daemon is up, a
\* reconcile makes every non-stopped serving project point at its current
\* running container.
QuiescentRoutesMatch ==
  (Serving /\ ~AnyActive) =>
    \A p \in Projs :
      IF stopped[p]
      THEN \A s \in Services : route[p][s] = None
      ELSE \A s \in Services :
        IF current[p] /= None /\ CtrS(containers, current[p], s) = "running"
        THEN route[p][s] = current[p]
        ELSE TRUE


LeadsTo(A, B) == [](A => <>B)

DeployFinishes ==
  \A d \in DepIds :
    LeadsTo(depStatus[d] \in {"pending", "running"},
            depStatus[d] \in {"succeeded", "failed"})

CleanupFinishes ==
  \A p \in Projs :
    LeadsTo(CleanupPending(p), ~CleanupPending(p))

RecoveryConverges ==
  []( (daemonUp /\ ~recovered) => <>recovered )

=============================================================================
