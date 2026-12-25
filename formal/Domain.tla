---------------------------- MODULE Domain --------------------------------
\* Structural model of domain ownership and Caddy route installation.
\*
\* Projects claim hosts through Apply/Rollback. API checks use the currently
\* visible spec (current spec when one exists, otherwise desired spec) and are
\* serialized by Handler.domainMu. Route rebuilds compute a complete snapshot
\* from current/pending deployments under the route lock and reject duplicate
\* hosts in ComputeRoutes.
\*
\* APICheck and RouteCheck are toggles used for necessity experiments:
\* disabling RouteCheck allows duplicate hosts to reach Caddy; disabling
\* APICheck allows duplicate visible claims through the API.
EXTENDS Naturals, FiniteSets, TLC

CONSTANTS
  Projs,        \* set of projects
  Hosts,        \* set of hostnames
  APICheck,     \* "on" or "off"
  RouteCheck    \* "on" or "off"

None == "none"

VARIABLES
  desired,      \* [Projs -> Hosts \cup {None}]
  current,      \* [Projs -> Hosts \cup {None}]: current succeeded deployment host
  deploying,    \* [Projs -> BOOLEAN]
  pendingHost,  \* [Projs -> Hosts \cup {None}]
  stopped,      \* [Projs -> BOOLEAN]
  history,      \* [Projs -> SUBSET Hosts]: succeeded deployment snapshots
  caddy         \* [Hosts -> SUBSET Projs]: Caddy routes installed per host

vars == <<desired, current, deploying, pendingHost, stopped, history, caddy>>

SpecHost(p) == IF current[p] /= None THEN current[p] ELSE desired[p]

Conflict(p, h) ==
  \E q \in Projs : q /= p /\ ~stopped[q] /\ SpecHost(q) = h

RouteHost(q, stp, cur, pend, dep, override) ==
  IF stp[q] THEN None
  ELSE IF q = override /\ dep[q] THEN pend[q]
  ELSE cur[q]

CandidateRoutes(stp, cur, pend, dep, override) ==
  [h \in Hosts |->
    {q \in Projs : RouteHost(q, stp, cur, pend, dep, override) = h}]

HasDuplicate(routes) ==
  \E h \in Hosts : Cardinality(routes[h]) > 1

RouteUpdateAllowed(routes) ==
  RouteCheck = "off" \/ ~HasDuplicate(routes)

Init ==
  /\ desired = [p \in Projs |-> None]
  /\ current = [p \in Projs |-> None]
  /\ deploying = [p \in Projs |-> FALSE]
  /\ pendingHost = [p \in Projs |-> None]
  /\ stopped = [p \in Projs |-> FALSE]
  /\ history = [p \in Projs |-> {}]
  /\ caddy = [h \in Hosts |-> {}]

\* ----------------------------------------------------------------------
\* API claims (domainMu)
\* ----------------------------------------------------------------------

Apply(p, h) ==
  /\ ~deploying[p]
  /\ (APICheck = "off" \/ ~Conflict(p, h))
  /\ desired' = [desired EXCEPT ![p] = h]
  /\ stopped' = [stopped EXCEPT ![p] = FALSE]
  /\ deploying' = [deploying EXCEPT ![p] = TRUE]
  /\ pendingHost' = [pendingHost EXCEPT ![p] = h]
  /\ UNCHANGED <<current, history, caddy>>

Rollback(p, h) ==
  /\ ~deploying[p]
  /\ h \in history[p]
  /\ (APICheck = "off" \/ ~Conflict(p, h))
  /\ stopped' = [stopped EXCEPT ![p] = FALSE]
  /\ deploying' = [deploying EXCEPT ![p] = TRUE]
  /\ pendingHost' = [pendingHost EXCEPT ![p] = h]
  /\ UNCHANGED <<desired, current, history, caddy>>

\* ----------------------------------------------------------------------
\* Route switch, rollback, and failure (routeMu)
\* ----------------------------------------------------------------------

Commit(p) ==
  LET routes == CandidateRoutes(stopped, current, pendingHost, deploying, p)
  IN /\ deploying[p]
     /\ pendingHost[p] /= None
     /\ RouteUpdateAllowed(routes)
     /\ caddy' = routes
     /\ current' = [current EXCEPT ![p] = pendingHost[p]]
     /\ history' = [history EXCEPT ![p] = history[p] \cup {pendingHost[p]}]
     /\ deploying' = [deploying EXCEPT ![p] = FALSE]
     /\ pendingHost' = [pendingHost EXCEPT ![p] = None]
     /\ stopped' = [stopped EXCEPT ![p] = FALSE]
     /\ UNCHANGED <<desired>>

FailDeploy(p) ==
  LET routes == CandidateRoutes(stopped, current, pendingHost, deploying, None)
  IN /\ deploying[p]
     /\ caddy' = IF RouteUpdateAllowed(routes) THEN routes ELSE caddy
     /\ deploying' = [deploying EXCEPT ![p] = FALSE]
     /\ pendingHost' = [pendingHost EXCEPT ![p] = None]
     /\ UNCHANGED <<desired, current, stopped, history>>

ReconcileRoutes ==
  LET routes == CandidateRoutes(stopped, current, pendingHost, deploying, None)
  IN /\ ~(\E p \in Projs : deploying[p])
     /\ RouteUpdateAllowed(routes)
     /\ caddy' = routes
     /\ UNCHANGED <<desired, current, deploying, pendingHost, stopped, history>>

Stop(p) ==
  LET stp == [stopped EXCEPT ![p] = TRUE]
      routes == CandidateRoutes(stp, current, pendingHost, deploying, None)
  IN /\ ~deploying[p]
     /\ stopped' = stp
     /\ caddy' = IF RouteUpdateAllowed(routes) THEN routes ELSE caddy
     /\ UNCHANGED <<desired, current, deploying, pendingHost, history>>

Down(p) == Stop(p)

Next ==
  \/ \E p \in Projs, h \in Hosts : Apply(p, h)
  \/ \E p \in Projs, h \in Hosts : Rollback(p, h)
  \/ \E p \in Projs : Commit(p)
  \/ \E p \in Projs : FailDeploy(p)
  \/ ReconcileRoutes
  \/ \E p \in Projs : Stop(p)

Spec == Init /\ [][Next]_vars

\* ----------------------------------------------------------------------
\* Invariants
\* ----------------------------------------------------------------------

TypeOK ==
  /\ desired \in [Projs -> Hosts \cup {None}]
  /\ current \in [Projs -> Hosts \cup {None}]
  /\ deploying \in [Projs -> BOOLEAN]
  /\ pendingHost \in [Projs -> Hosts \cup {None}]
  /\ stopped \in [Projs -> BOOLEAN]
  /\ history \in [Projs -> SUBSET Hosts]
  /\ caddy \in [Hosts -> SUBSET Projs]

\* No host is installed with two different project routes.
UniqueCaddyHosts ==
  \A h \in Hosts : Cardinality(caddy[h]) <= 1

\* Every installed route points at that project's current succeeded host and is
\* not stopped.
CaddyRoutesAreCurrent ==
  \A h \in Hosts, p \in Projs :
    p \in caddy[h] => ~stopped[p] /\ current[p] = h

\* The pending deployment host is always a host in the current desired/rollback
\* target when a deployment is active.

\* With API checks enabled, two first-time projects cannot both hold the same
\* pending host at the same time.
FirstClaimUnique ==
  \A p \in Projs, q \in Projs, h \in Hosts :
    p /= q /\ deploying[p] /\ deploying[q]
    /\ pendingHost[p] = h /\ pendingHost[q] = h
    /\ current[p] = None /\ current[q] = None
    => FALSE

PendingWellFormed ==
  \A p \in Projs :
    deploying[p] => pendingHost[p] \in Hosts

=============================================================================
