---------------------------- MODULE Hardvoxel ----------------------------
\* Abstract model of Hardvoxel's deploy, rollback, routing, and crash
\* recovery protocol.
\*
\* The model deliberately abstracts away image versions/pulls, secrets,
\* health-check probe timing, multi-service projects, pruning, and domain
\* conflicts. Each project has one service and one host; deployment IDs are
\* drawn from a finite set.
\*
\* External operations are not atomic across the runtime, SQLite, and Caddy.
\* Every step that touches one of those systems is a separate action, and a
\* crash may happen between any two actions.
EXTENDS Naturals, FiniteSets, TLC

CONSTANTS
  Projs,        \* set of projects
  DepIds,       \* finite set of deployment IDs
  Strategy      \* "rolling" or "recreate"

None == "none"

Statuses == {"none", "pending", "running", "succeeded", "failed"}
Stages == {"none", "preparing", "ready", "routed", "cleanup"}
ContainerStates == {"none", "running", "stopped"}

VARIABLES
  depStatus,    \* [DepIds -> Statuses]
  depOwner,     \* [DepIds -> Projs \cup {None}]
  depStage,     \* [DepIds -> Stages]: in-flight deploy/cleanup stage
  current,      \* [Projs -> DepIds \cup {None}] current_deployment_id
  stopped,      \* [Projs -> BOOLEAN] stopped_at IS NOT NULL
  containers,   \* [DepIds -> ContainerStates] runtime container per deployment
  route,        \* [Projs -> DepIds \cup {None}] Caddy upstream for project host
  daemonUp,     \* BOOLEAN
  recovered,    \* BOOLEAN: startup Recover has run since the last crash
  servedBefore  \* [Projs -> BOOLEAN]: project served and has not been Downed

vars == <<depStatus, depOwner, depStage, current, stopped, containers, route,
          daemonUp, recovered, servedBefore>>

Active(d) == depStatus[d] \in {"pending", "running"}
ActivesOf(p) == {d \in DepIds : depOwner[d] = p /\ Active(d)}
NoActive(p) == ActivesOf(p) = {}
CleanupPending(p) == \E d \in DepIds : depOwner[d] = p /\ depStage[d] = "cleanup"
Unused == {d \in DepIds : depStatus[d] = "none"}
AnyActive == \E d \in DepIds : Active(d)
RouteLocked == \E d \in DepIds : depStage[d] = "routed"
Serving == daemonUp /\ recovered

Ctr(ctrs, d) == IF d = None THEN "none" ELSE ctrs[d]

\* Route computed by collectRoutes/ComputeRoutes from state and running
\* containers, without an override for an in-flight deployment. A project is
\* skipped when stopped or when it has no succeeded current deployment; a
\* container from a non-succeeded deployment is not routable.
StateRoute(p, ctrs) ==
  IF stopped[p] THEN None
  ELSE IF current[p] /= None /\ Ctr(ctrs, current[p]) = "running" THEN current[p]
  ELSE None

\* Deployment IDs are interchangeable in this model.
Symmetry == Permutations(DepIds)

\* ----------------------------------------------------------------------
\* Initial state
\* ----------------------------------------------------------------------

Init ==
  /\ depStatus = [d \in DepIds |-> "none"]
  /\ depOwner = [d \in DepIds |-> None]
  /\ depStage = [d \in DepIds |-> "none"]
  /\ current = [p \in Projs |-> None]
  /\ stopped = [p \in Projs |-> FALSE]
  /\ containers = [d \in DepIds |-> "none"]
  /\ route = [p \in Projs |-> None]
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
  /\ stopped' = [stopped EXCEPT ![p] = FALSE]
  /\ UNCHANGED <<current, containers, route, daemonUp, recovered,
                 servedBefore>>

\* Deploy starts: UpdateDeployment(pending -> running). The per-project lock
\* makes a pending deploy wait until post-commit cleanup of the previous
\* deploy has finished.
StartDeploy(d) ==
  /\ Serving
  /\ depStatus[d] = "pending"
  /\ ~CleanupPending(depOwner[d])
  /\ depStatus' = [depStatus EXCEPT ![d] = "running"]
  /\ depStage' = [depStage EXCEPT ![d] = "preparing"]
  /\ UNCHANGED <<depOwner, current, stopped, containers, route, daemonUp,
                 recovered, servedBefore>>

\* Recreate strategy stops the old container before creating the new one so
\* published ports or volumes do not conflict.
StopOldForRecreate(d) ==
  LET p == depOwner[d]
      old == current[p]
  IN /\ Serving
     /\ Strategy = "recreate"
     /\ depStatus[d] = "running"
     /\ depStage[d] = "preparing"
     /\ old /= None
     /\ Ctr(containers, old) = "running"
     /\ containers' = [containers EXCEPT ![old] = "stopped"]
     /\ UNCHANGED <<depStatus, depOwner, depStage, current, stopped, route,
                    daemonUp, recovered, servedBefore>>

\* Pull/create/start/health succeeds for the new container. Under recreate,
\* the old container must already be stopped.
Prepare(d) ==
  LET p == depOwner[d]
      old == current[p]
  IN /\ Serving
     /\ depStatus[d] = "running"
     /\ depStage[d] = "preparing"
     /\ (Strategy /= "recreate"
         \/ old = None
         \/ Ctr(containers, old) /= "running")
     /\ containers' = [containers EXCEPT ![d] = "running"]
     /\ depStage' = [depStage EXCEPT ![d] = "ready"]
     /\ UNCHANGED <<depStatus, depOwner, current, stopped, route, daemonUp,
                    recovered, servedBefore>>

\* fail() before SucceedDeployment: remove the new container, restart old
\* containers stopped by this deploy, mark the deployment failed. The actual
\* code calls reconcileRoutes here and ignores its error; route repair is a
\* separate action in this model.
FailDeploy(d) ==
  LET p == depOwner[d]
      old == current[p]
      nextContainers ==
        [x \in DepIds |->
          IF x = d THEN "none"
          ELSE IF x = old /\ old /= None /\ Ctr(containers, old) = "stopped"
            THEN "running"
          ELSE containers[x]]
  IN /\ Serving
     /\ ~RouteLocked
     /\ depStatus[d] = "running"
     /\ depStage[d] \in {"preparing", "ready"}
     /\ containers' = nextContainers
     /\ depStatus' = [depStatus EXCEPT ![d] = "failed"]
     /\ depStage' = [depStage EXCEPT ![d] = "none"]
     /\ route' = [q \in Projs |-> StateRoute(q, nextContainers)]
     /\ UNCHANGED <<depOwner, current, stopped, daemonUp, recovered,
                    servedBefore>>

\* SetRoutes with overrides for d: Caddy gets a complete rebuilt route set.
\* The new deployment's route is active before SucceedDeployment commits.
SwitchRoute(d) ==
  LET p == depOwner[d]
  IN /\ Serving
     /\ ~RouteLocked
     /\ depStatus[d] = "running"
     /\ depStage[d] = "ready"
     /\ containers[d] = "running"
     /\ depStage' = [depStage EXCEPT ![d] = "routed"]
     /\ route' = [q \in Projs |->
                    IF q = p /\ ~stopped[p] THEN d
                    ELSE StateRoute(q, containers)]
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
     /\ current' = [current EXCEPT ![p] = d]
     /\ stopped' = [stopped EXCEPT ![p] = FALSE]
     /\ servedBefore' = [servedBefore EXCEPT ![p] = TRUE]
     /\ UNCHANGED <<depOwner, containers, route, daemonUp, recovered>>

\* SucceedDeployment returns an error: fail() removes the new container and
\* restores old containers, which have not been retired yet.
CommitFail(d) ==
  LET p == depOwner[d]
      old == current[p]
      nextContainers ==
        [x \in DepIds |->
          IF x = d THEN "none"
          ELSE IF x = old /\ old /= None /\ Ctr(containers, old) = "stopped"
            THEN "running"
          ELSE containers[x]]
  IN /\ Serving
     /\ depStatus[d] = "running"
     /\ depStage[d] = "routed"
     /\ containers' = nextContainers
     /\ depStatus' = [depStatus EXCEPT ![d] = "failed"]
     /\ depStage' = [depStage EXCEPT ![d] = "none"]
     /\ route' = [q \in Projs |-> StateRoute(q, nextContainers)]
     /\ UNCHANGED <<depOwner, current, stopped, daemonUp, recovered,
                    servedBefore>>

\* RetireOld runs after Commit: stop/remove old containers. Best-effort errors
\* are logged and ignored by the Go code; this action models successful calls.
\* If the daemon crashes before this action, old containers are left behind but
\* the new deployment is already committed and serving.
RetireOld(d) ==
  LET p == depOwner[d]
  IN /\ Serving
     /\ depStatus[d] = "succeeded"
     /\ depStage[d] = "cleanup"
     /\ containers' =
          [x \in DepIds |->
            IF depOwner[x] = p /\ x /= d THEN "none" ELSE containers[x]]
     /\ depStage' = [depStage EXCEPT ![d] = "none"]
     /\ UNCHANGED <<depStatus, depOwner, current, stopped, route, daemonUp,
                    recovered, servedBefore>>

\* Rebuild the complete route set from state and running containers. This
\* models periodic/startup reconciliation when no deployment is active; direct
\* reconciles after stop/down/fail are folded into those actions or abstracted.
ReconcileRoutes ==
  /\ Serving
  /\ ~RouteLocked
  /\ ~AnyActive
  /\ route' = [q \in Projs |-> StateRoute(q, containers)]
  /\ UNCHANGED <<depStatus, depOwner, depStage, current, stopped, containers,
                 daemonUp, recovered, servedBefore>>

\* Stop waits for the per-project deploy lock, then stops all containers,
\* marks the project stopped, and reconciles routes.
Stop(p) ==
  /\ Serving
  /\ ~RouteLocked
  /\ NoActive(p)
  /\ ~CleanupPending(p)
  /\ containers' = [x \in DepIds |->
                      IF depOwner[x] = p THEN "stopped" ELSE containers[x]]
  /\ stopped' = [stopped EXCEPT ![p] = TRUE]
  /\ route' = [q \in Projs |->
                 IF q = p THEN None
                 ELSE StateRoute(q, containers')]
  /\ UNCHANGED <<depStatus, depOwner, depStage, current, daemonUp, recovered,
                 servedBefore>>

\* Down removes containers and the network, marks the project stopped, and
\* reconciles routes.
Down(p) ==
  /\ Serving
  /\ ~RouteLocked
  /\ NoActive(p)
  /\ ~CleanupPending(p)
  /\ containers' = [x \in DepIds |->
                      IF depOwner[x] = p THEN "none" ELSE containers[x]]
  /\ stopped' = [stopped EXCEPT ![p] = TRUE]
  /\ servedBefore' = [servedBefore EXCEPT ![p] = FALSE]
  /\ route' = [q \in Projs |->
                 IF q = p THEN None
                 ELSE StateRoute(q, containers')]
  /\ UNCHANGED <<depStatus, depOwner, depStage, current, daemonUp, recovered>>

\* ----------------------------------------------------------------------
\* Crash and startup recovery
\* ----------------------------------------------------------------------

\* The daemon loses in-flight goroutines. SQLite state, containers, and Caddy
\* routes persist as they were at the last completed action.
Crash ==
  /\ daemonUp
  /\ daemonUp' = FALSE
  /\ recovered' = FALSE
  /\ UNCHANGED <<depStatus, depOwner, depStage, current, stopped, containers,
                 route, servedBefore>>

\* Start: MarkInterruptedDeployments marks pending/running as failed; any
\* post-commit cleanup goroutine is gone, so stages reset to none.
Restart ==
  /\ ~daemonUp
  /\ daemonUp' = TRUE
  /\ depStatus' = [d \in DepIds |->
                     IF depStatus[d] \in {"pending", "running"} THEN "failed"
                     ELSE depStatus[d]]
  /\ depStage' = [d \in DepIds |-> "none"]
  /\ UNCHANGED <<depOwner, current, stopped, containers, route, recovered,
                 servedBefore>>

\* Recover: remove containers from failed deployments, then restart containers
\* of the last successful deployment for non-stopped projects.
Recover ==
  LET nextContainers ==
        [x \in DepIds |->
          IF depStatus[x] = "failed" THEN "none"
          ELSE IF (\E p \in Projs :
                     ~stopped[p] /\ current[p] = x /\ containers[x] = "stopped")
            THEN "running"
          ELSE containers[x]]
  IN /\ daemonUp
     /\ ~recovered
     /\ recovered' = TRUE
     /\ containers' = nextContainers
     /\ route' = [q \in Projs |-> StateRoute(q, nextContainers)]
     /\ UNCHANGED <<depStatus, depOwner, depStage, current, stopped,
                    servedBefore, daemonUp>>

\* ----------------------------------------------------------------------
\* Specification
\* ----------------------------------------------------------------------

Next ==
  \/ \E p \in Projs, d \in DepIds : Apply(p, d)
  \/ \E p \in Projs, src \in DepIds, d \in DepIds : Rollback(p, src, d)
  \/ \E d \in DepIds : StartDeploy(d)
  \/ \E d \in DepIds : StopOldForRecreate(d)
  \/ \E d \in DepIds : Prepare(d)
  \/ \E d \in DepIds : FailDeploy(d)
  \/ \E d \in DepIds : SwitchRoute(d)
  \/ \E d \in DepIds : Commit(d)
  \/ \E d \in DepIds : CommitFail(d)
  \/ \E d \in DepIds : RetireOld(d)
  \/ ReconcileRoutes
  \/ \E p \in Projs : Stop(p)
  \/ \E p \in Projs : Down(p)
  \/ Crash
  \/ Restart
  \/ Recover

Spec == Init /\ [][Next]_vars

\* Fairness for optional liveness checks: enabled recovery/route repair steps
\* cannot be postponed forever, and a crashed daemon eventually restarts.
LiveSpec ==
  Spec
  /\ WF_vars(Restart)
  /\ SF_vars(ReconcileRoutes)
  /\ SF_vars(Recover)

\* ----------------------------------------------------------------------
\* Invariants and properties
\* ----------------------------------------------------------------------

TypeOK ==
  /\ depStatus \in [DepIds -> Statuses]
  /\ depOwner \in [DepIds -> Projs \cup {None}]
  /\ depStage \in [DepIds -> Stages]
  /\ current \in [Projs -> DepIds \cup {None}]
  /\ stopped \in [Projs -> BOOLEAN]
  /\ containers \in [DepIds -> ContainerStates]
  /\ route \in [Projs -> DepIds \cup {None}]
  /\ daemonUp \in BOOLEAN
  /\ recovered \in BOOLEAN
  /\ servedBefore \in [Projs -> BOOLEAN]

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
    depStatus[d] = "none" => depOwner[d] = None /\ depStage[d] = "none"
                                 /\ containers[d] = "none"

StoppedNotRouted ==
  \A p \in Projs : stopped[p] => route[p] = None

\* After recovery, every non-stopped project that had a serving deployment
\* must still have a running container for its current deployment. This is the
\* availability property that catches retiring old containers before commit.
RecoveredProjectServes ==
  (daemonUp /\ recovered /\ ~AnyActive) =>
    \A p \in Projs :
      IF ~stopped[p] /\ current[p] /= None /\ servedBefore[p]
      THEN Ctr(containers, current[p]) = "running"
      ELSE TRUE


Settled(p) ==
  daemonUp /\ recovered /\ ~stopped[p] /\ current[p] /= None
  /\ Ctr(containers, current[p]) = "running"
  /\ NoActive(p) /\ ~CleanupPending(p)

SettledRouteMatches ==
  \A p \in Projs : Settled(p) => route[p] = current[p]

\* Quiescent route repair: once no deploy is active and the daemon is up, a
\* reconcile makes every non-stopped serving project point at its current
\* running container.
QuiescentRoutesMatch ==
  (daemonUp /\ ~AnyActive) =>
    \A p \in Projs :
      IF stopped[p]
      THEN route[p] = None
      ELSE IF current[p] /= None /\ Ctr(containers, current[p]) = "running"
      THEN route[p] = current[p]
      ELSE TRUE

=============================================================================
