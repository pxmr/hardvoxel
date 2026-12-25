---------------------------- MODULE Environments ----------------------------
\* Abstract model of environment overlay resolution and project isolation.
\*
\* Overlays are resolved client-side before validation into a concrete project
\* name and host. An environment can share a project intentionally or override
\* the project name to deploy in parallel. The server then operates on the
\* resolved project only.
EXTENDS Naturals, FiniteSets, TLC

CONSTANTS
  Envs,         \* environment overlay names
  Projs,        \* possible resolved project names
  Hosts,        \* possible app hostnames
  DepIds        \* finite set of deployment IDs

None == "none"
Statuses == {"none", "succeeded"}

VARIABLES
  target,       \* [Envs -> Projs \cup {None}]: resolved project name
  domain,       \* [Envs -> Hosts \cup {None}]: resolved app hostname
  depStatus,    \* [DepIds -> Statuses]
  depOwner,     \* [DepIds -> Projs \cup {None}]
  depHost,      \* [DepIds -> Hosts \cup {None}]
  current,      \* [Projs -> DepIds \cup {None}]
  stopped,      \* [Projs -> BOOLEAN]
  routes        \* [Hosts -> Projs \cup {None}]

vars == <<target, domain, depStatus, depOwner, depHost, current, stopped, routes>>

Init ==
  /\ target = [e \in Envs |-> None]
  /\ domain = [e \in Envs |-> None]
  /\ depStatus = [d \in DepIds |-> "none"]
  /\ depOwner = [d \in DepIds |-> None]
  /\ depHost = [d \in DepIds |-> None]
  /\ current = [p \in Projs |-> None]
  /\ stopped = [p \in Projs |-> FALSE]
  /\ routes = [h \in Hosts |-> None]

\* Config load: deep-merge the selected environment overlay and resolve it to
\* a concrete project and hostname. Nothing on the server changes.
Resolve(e, p, h) ==
  /\ e \in Envs
  /\ p \in Projs
  /\ h \in Hosts
  /\ target' = [target EXCEPT ![e] = p]
  /\ domain' = [domain EXCEPT ![e] = h]
  /\ UNCHANGED <<depStatus, depOwner, depHost, current, stopped, routes>>

CurrentHost(p) ==
  IF current[p] = None THEN None ELSE depHost[current[p]]

Conflict(p, h) ==
  \E q \in Projs :
    q /= p /\ ~stopped[q] /\ current[q] /= None /\ depHost[current[q]] = h

RemoveProjectRoute(r, p) ==
  [h \in Hosts |-> IF r[h] = p THEN None ELSE r[h]]

\* Apply the already-resolved config for environment e. Domain conflicts are
\* rejected before mutating any project state; only target[e] is changed.
Apply(e, d) ==
  LET p == target[e]
      h == domain[e]
      nextRoutes == [RemoveProjectRoute(routes, p) EXCEPT ![h] = p]
  IN /\ p /= None
     /\ h /= None
     /\ depStatus[d] = "none"
     /\ ~Conflict(p, h)
     /\ depStatus' = [depStatus EXCEPT ![d] = "succeeded"]
     /\ depOwner' = [depOwner EXCEPT ![d] = p]
     /\ depHost' = [depHost EXCEPT ![d] = h]
     /\ current' = [current EXCEPT ![p] = d]
     /\ stopped' = [stopped EXCEPT ![p] = FALSE]
     /\ routes' = nextRoutes
     /\ UNCHANGED <<target, domain>>

\* Stop/down acts only on the environment's resolved project and removes its
\* routes while leaving other projects alone.
Stop(e) ==
  LET p == target[e]
  IN /\ p /= None
     /\ stopped' = [stopped EXCEPT ![p] = TRUE]
     /\ routes' = RemoveProjectRoute(routes, p)
     /\ UNCHANGED <<target, domain, depStatus, depOwner, depHost, current>>

Next ==
  \/ \E e \in Envs, p \in Projs, h \in Hosts : Resolve(e, p, h)
  \/ \E e \in Envs, d \in DepIds : Apply(e, d)
  \/ \E e \in Envs : Stop(e)

Spec == Init /\ [][Next]_vars

TypeOK ==
  /\ target \in [Envs -> Projs \cup {None}]
  /\ domain \in [Envs -> Hosts \cup {None}]
  /\ depStatus \in [DepIds -> Statuses]
  /\ depOwner \in [DepIds -> Projs \cup {None}]
  /\ depHost \in [DepIds -> Hosts \cup {None}]
  /\ current \in [Projs -> DepIds \cup {None}]
  /\ stopped \in [Projs -> BOOLEAN]
  /\ routes \in [Hosts -> Projs \cup {None}]

RoutePointsToCurrent ==
  \A h \in Hosts :
    routes[h] /= None =>
      LET p == routes[h]
      IN /\ ~stopped[p]
         /\ current[p] /= None
         /\ depOwner[current[p]] = p
         /\ depHost[current[p]] = h

\* Parallel environments with different resolved projects cannot own the same
\* host in their current deployment.
DistinctProjectHosts ==
  \A p \in Projs, q \in Projs :
    p /= q /\ ~stopped[p] /\ ~stopped[q]
    /\ current[p] /= None /\ current[q] /= None
    => depHost[current[p]] /= depHost[current[q]]

\* Every route for a non-stopped project points at its current host.
CurrentHostsRouted ==
  \A p \in Projs :
    ~stopped[p] /\ current[p] /= None =>
      routes[depHost[current[p]]] = p

\* Transition properties showing environment operations are project-scoped.
ResolveOnlyChangesResolution ==
  [][ \E e \in Envs, p \in Projs, h \in Hosts :
        Resolve(e, p, h) =>
          /\ current' = current
          /\ stopped' = stopped
          /\ routes' = routes ]_vars

ApplyOnlyTargetsResolvedProject ==
  [][ \E e \in Envs, d \in DepIds :
        Apply(e, d) =>
          \A q \in Projs :
            q /= target[e] =>
              /\ current'[q] = current[q]
              /\ stopped'[q] = stopped[q]
              /\ \A h \in Hosts : (routes'[h] = q) = (routes[h] = q) ]_vars

StopOnlyTargetsResolvedProject ==
  [][ \E e \in Envs :
        Stop(e) =>
          \A q \in Projs :
            q /= target[e] =>
              /\ current'[q] = current[q]
              /\ stopped'[q] = stopped[q]
              /\ \A h \in Hosts : (routes'[h] = q) = (routes[h] = q) ]_vars

=============================================================================
