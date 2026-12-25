---------------------------- MODULE Isolation ----------------------------
\* Abstract model of container configuration validation and the runtime
\* hardening baseline applied to every deployment and rollback.
\*
\* Unsafe runtime fields (privileged mode, host namespaces, devices, host
\* bind mounts, or extra capabilities) are rejected before deployment. A valid
\* request may choose a process limit within bounds and a read-only root
\* filesystem. BuildContainer always adds the fixed isolation baseline.
EXTENDS Naturals, FiniteSets, TLC

CONSTANTS
  Projs,        \* set of projects
  DepIds,       \* finite set of deployment IDs
  DefaultPIDs,  \* default process limit
  MaxPIDs       \* maximum configurable process limit

None == "none"
Statuses == {"none", "succeeded"}

EmptySnapshot == [pids |-> 0, readOnly |-> FALSE]

EmptyProfile ==
  [noNewPrivileges |-> FALSE,
   capDrop |-> "none",
   capAdd |-> {},
   privileged |-> FALSE,
   hostMounts |-> FALSE,
   pids |-> 0,
   readOnly |-> FALSE]

BaselineCaps ==
  {"CHOWN", "DAC_OVERRIDE", "FOWNER", "FSETID", "KILL",
   "NET_BIND_SERVICE", "SETGID", "SETUID"}

DangerousCaps == {"NET_ADMIN", "NET_RAW", "SYS_ADMIN"}

\* Representative requests: defaults, valid bounds, invalid bounds, and
\* requests containing rejected unsafe runtime options.
Requests ==
  {
    [useDefault |-> TRUE,  pids |-> 0,             readOnly |-> FALSE, unsafe |-> FALSE],
    [useDefault |-> TRUE,  pids |-> 0,             readOnly |-> TRUE,  unsafe |-> FALSE],
    [useDefault |-> FALSE, pids |-> 1,             readOnly |-> FALSE, unsafe |-> FALSE],
    [useDefault |-> FALSE, pids |-> DefaultPIDs,   readOnly |-> TRUE,  unsafe |-> FALSE],
    [useDefault |-> FALSE, pids |-> MaxPIDs,       readOnly |-> FALSE, unsafe |-> FALSE],
    [useDefault |-> FALSE, pids |-> 0,             readOnly |-> FALSE, unsafe |-> FALSE],
    [useDefault |-> FALSE, pids |-> MaxPIDs + 1,   readOnly |-> FALSE, unsafe |-> FALSE],
    [useDefault |-> TRUE,  pids |-> 0,             readOnly |-> FALSE, unsafe |-> TRUE],
    [useDefault |-> FALSE, pids |-> DefaultPIDs,   readOnly |-> FALSE, unsafe |-> TRUE]
  }

ValidRequest(req) ==
  /\ ~req.unsafe
  /\ (req.useDefault \/ (req.pids >= 1 /\ req.pids <= MaxPIDs))

SnapshotOf(req) ==
  [pids |-> IF req.useDefault THEN DefaultPIDs ELSE req.pids,
   readOnly |-> req.readOnly]

BuildProfile(snapshot) ==
  [noNewPrivileges |-> TRUE,
   capDrop |-> "ALL",
   capAdd |-> BaselineCaps,
   privileged |-> FALSE,
   hostMounts |-> FALSE,
   pids |-> snapshot.pids,
   readOnly |-> snapshot.readOnly]

Hardened(profile) ==
  /\ profile.noNewPrivileges = TRUE
  /\ profile.capDrop = "ALL"
  /\ profile.capAdd \subseteq BaselineCaps
  /\ profile.capAdd \cap DangerousCaps = {}
  /\ profile.privileged = FALSE
  /\ profile.hostMounts = FALSE
  /\ profile.pids >= 1
  /\ profile.pids <= MaxPIDs

VARIABLES
  depStatus,      \* [DepIds -> Statuses]
  depOwner,       \* [DepIds -> Projs \cup {None}]
  snapshots,        \* [DepIds -> Snapshot]
  profiles,         \* [DepIds -> ContainerProfile]
  rollbackSource,   \* [DepIds -> DepIds \cup {None}]
  rollbackSnapshot, \* [DepIds -> Snapshot] captured at rollback creation
  current           \* [Projs -> DepIds \cup {None}]

vars == <<depStatus, depOwner, snapshots, profiles, rollbackSource,
          rollbackSnapshot, current>>

Init ==
  /\ depStatus = [d \in DepIds |-> "none"]
  /\ depOwner = [d \in DepIds |-> None]
  /\ snapshots = [d \in DepIds |-> EmptySnapshot]
  /\ profiles = [d \in DepIds |-> EmptyProfile]
  /\ rollbackSource = [d \in DepIds |-> None]
  /\ rollbackSnapshot = [d \in DepIds |-> EmptySnapshot]
  /\ current = [p \in Projs |-> None]

Deploy(p, d, req) ==
  /\ p \in Projs
  /\ d \in DepIds
  /\ req \in Requests
  /\ ValidRequest(req)
  /\ depStatus[d] = "none"
  /\ depStatus' = [depStatus EXCEPT ![d] = "succeeded"]
  /\ depOwner' = [depOwner EXCEPT ![d] = p]
  /\ snapshots' = [snapshots EXCEPT ![d] = SnapshotOf(req)]
  /\ profiles' = [profiles EXCEPT ![d] = BuildProfile(SnapshotOf(req))]
  /\ rollbackSource' = [rollbackSource EXCEPT ![d] = None]
  /\ rollbackSnapshot' = [rollbackSnapshot EXCEPT ![d] = EmptySnapshot]
  /\ current' = [current EXCEPT ![p] = d]

\* Rollback rebuilds the container from the source deployment's snapshot,
\* preserving its process limit and root-filesystem choice.
Rollback(p, src, d) ==
  /\ p \in Projs
  /\ d \in DepIds
  /\ depStatus[src] = "succeeded"
  /\ depOwner[src] = p
  /\ depStatus[d] = "none"
  /\ depStatus' = [depStatus EXCEPT ![d] = "succeeded"]
  /\ depOwner' = [depOwner EXCEPT ![d] = p]
  /\ snapshots' = [snapshots EXCEPT ![d] = snapshots[src]]
  /\ profiles' = [profiles EXCEPT ![d] = BuildProfile(snapshots[src])]
  /\ rollbackSource' = [rollbackSource EXCEPT ![d] = src]
  /\ rollbackSnapshot' = [rollbackSnapshot EXCEPT ![d] = snapshots[src]]
  /\ current' = [current EXCEPT ![p] = d]

Prune(d) ==
  /\ d \in DepIds
  /\ depStatus[d] = "succeeded"
  /\ \A p \in Projs : current[p] /= d
  /\ depStatus' = [depStatus EXCEPT ![d] = "none"]
  /\ depOwner' = [depOwner EXCEPT ![d] = None]
  /\ snapshots' = [snapshots EXCEPT ![d] = EmptySnapshot]
  /\ profiles' = [profiles EXCEPT ![d] = EmptyProfile]
  /\ rollbackSource' = [rollbackSource EXCEPT ![d] = None]
  /\ rollbackSnapshot' = [rollbackSnapshot EXCEPT ![d] = EmptySnapshot]
  /\ UNCHANGED <<current>>

Next ==
  \/ \E p \in Projs, d \in DepIds, req \in Requests : Deploy(p, d, req)
  \/ \E p \in Projs, src \in DepIds, d \in DepIds : Rollback(p, src, d)
  \/ \E d \in DepIds : Prune(d)

Spec == Init /\ [][Next]_vars

TypeOK ==
  /\ depStatus \in [DepIds -> Statuses]
  /\ depOwner \in [DepIds -> Projs \cup {None}]
  /\ rollbackSource \in [DepIds -> DepIds \cup {None}]
  /\ current \in [Projs -> DepIds \cup {None}]
  /\ rollbackSnapshot \in [DepIds -> [pids: Nat, readOnly: BOOLEAN]]
  /\ \A d \in DepIds :
       depStatus[d] = "none" =>
         /\ snapshots[d] = EmptySnapshot
         /\ profiles[d] = EmptyProfile
         /\ rollbackSource[d] = None
         /\ rollbackSnapshot[d] = EmptySnapshot
         /\ depOwner[d] = None

CurrentOwnedByProject ==
  \A p \in Projs : current[p] /= None => depOwner[current[p]] = p

CurrentSucceeded ==
  \A p \in Projs : current[p] /= None => depStatus[current[p]] = "succeeded"

SnapshotBounds ==
  \A d \in DepIds :
    snapshots[d] /= EmptySnapshot =>
      /\ snapshots[d].pids >= 1
      /\ snapshots[d].pids <= MaxPIDs
      /\ snapshots[d].readOnly \in BOOLEAN

AllContainersHardened ==
  \A d \in DepIds :
    profiles[d] /= EmptyProfile => Hardened(profiles[d])

CurrentContainerHardened ==
  \A p \in Projs :
    current[p] /= None => Hardened(profiles[current[p]])

DangerousCapabilitiesDropped ==
  \A d \in DepIds :
    profiles[d] /= EmptyProfile =>
      /\ profiles[d].capDrop = "ALL"
      /\ profiles[d].capAdd \cap DangerousCaps = {}
      /\ profiles[d].privileged = FALSE
      /\ profiles[d].hostMounts = FALSE

NoNewPrivilegesAlways ==
  \A d \in DepIds :
    profiles[d] /= EmptyProfile => profiles[d].noNewPrivileges = TRUE

\* Rollback output is rebuilt from the pinned source snapshot, not from
\* current defaults or mutable flags.
RollbackPreservesIsolation ==
  \A d \in DepIds :
    rollbackSource[d] /= None =>
      /\ snapshots[d] = rollbackSnapshot[d]
      /\ profiles[d] = BuildProfile(rollbackSnapshot[d])

\* Invalid and unsafe requests are rejected before any deployment mutation.
UnsafeRequestsRejected ==
  [][ \A p \in Projs, d \in DepIds, req \in Requests :
        Deploy(p, d, req) => ValidRequest(req) ]_vars

=============================================================================
