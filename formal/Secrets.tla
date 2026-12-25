---------------------------- MODULE Secrets ----------------------------
\* Abstract model of versioned secrets and exact rollback snapshots.
\*
\* Secret content-addressed version IDs are immutable: setting a secret creates
\* a fresh version and current pointers change, while old versions remain
\* readable until the secret is removed. Deployments capture a full version
\* map. Rollback copies a succeeded deployment's map and only commits while
\* every pinned version is still available; it never mutates current secrets.
EXTENDS Naturals, FiniteSets, TLC

CONSTANTS
  Projs,        \* set of projects
  DepIds,       \* finite set of deployment IDs
  Secrets,      \* secret names required by every project
  Versions      \* finite set of content-addressed version IDs

None == "none"
Statuses == {"none", "pending", "succeeded", "failed"}

EmptySecretMap == [s \in Secrets |-> None]

VARIABLES
  depStatus,      \* [DepIds -> Statuses]
  depOwner,       \* [DepIds -> Projs \cup {None}]
  depSecrets,     \* [DepIds -> [Secrets -> Versions \cup {None}]]
  rollbackSource, \* [DepIds -> DepIds \cup {None}]
  active,         \* [Projs -> DepIds \cup {None}]
  current,        \* [Projs -> DepIds \cup {None}]
  currentSecret,  \* [Projs -> [Secrets -> Versions \cup {None}]]
  secretVersions, \* [Projs -> [Secrets -> SUBSET Versions]]
  usedVersions    \* SUBSET Versions: immutable content ever created

vars == <<depStatus, depOwner, depSecrets, rollbackSource, active, current,
          currentSecret, secretVersions, usedVersions>>

NoActive(p) == active[p] = None

SetCurrentSecret(p, s, v) ==
  [currentSecret EXCEPT ![p] = [currentSecret[p] EXCEPT ![s] = v]]

SetSecretVersions(p, s, versions) ==
  [secretVersions EXCEPT ![p] = [secretVersions[p] EXCEPT ![s] = versions]]

AllAvailable(p, snapshot) ==
  \A s \in Secrets : snapshot[s] \in secretVersions[p][s]

Init ==
  /\ depStatus = [d \in DepIds |-> "none"]
  /\ depOwner = [d \in DepIds |-> None]
  /\ depSecrets = [d \in DepIds |-> EmptySecretMap]
  /\ rollbackSource = [d \in DepIds |-> None]
  /\ active = [p \in Projs |-> None]
  /\ current = [p \in Projs |-> None]
  /\ currentSecret = [p \in Projs |-> EmptySecretMap]
  /\ secretVersions = [p \in Projs |-> [s \in Secrets |-> {}]]
  /\ usedVersions = {}

\* Create a fresh immutable secret version and point the current secret at it.
SetSecret(p, s, v) ==
  /\ v \notin secretVersions[p][s]
  /\ currentSecret' = SetCurrentSecret(p, s, v)
  /\ secretVersions' = SetSecretVersions(p, s, secretVersions[p][s] \cup {v})
  /\ usedVersions' = usedVersions \cup {v}
  /\ UNCHANGED <<depStatus, depOwner, depSecrets, rollbackSource, active, current>>

\* Remove the current secret and all of its versions.
RemoveSecret(p, s) ==
  /\ currentSecret[p][s] /= None
  /\ currentSecret' = SetCurrentSecret(p, s, None)
  /\ secretVersions' = SetSecretVersions(p, s, {})
  /\ UNCHANGED <<depStatus, depOwner, depSecrets, rollbackSource, active, current,
                 usedVersions>>

\* A normal deploy captures the current version of every referenced secret.
Apply(p, d) ==
  /\ NoActive(p)
  /\ depStatus[d] = "none"
  /\ \A s \in Secrets : currentSecret[p][s] /= None
  /\ depStatus' = [depStatus EXCEPT ![d] = "pending"]
  /\ depOwner' = [depOwner EXCEPT ![d] = p]
  /\ depSecrets' = [depSecrets EXCEPT ![d] = currentSecret[p]]
  /\ rollbackSource' = [rollbackSource EXCEPT ![d] = None]
  /\ active' = [active EXCEPT ![p] = d]
  /\ UNCHANGED <<current, currentSecret, secretVersions, usedVersions>>

\* Create a rollback deployment from a succeeded snapshot. The version map is
\* copied and remains immutable; secret storage is untouched.
CreateRollback(p, src, d) ==
  /\ NoActive(p)
  /\ depOwner[src] = p
  /\ depStatus[src] = "succeeded"
  /\ depStatus[d] = "none"
  /\ depStatus' = [depStatus EXCEPT ![d] = "pending"]
  /\ depOwner' = [depOwner EXCEPT ![d] = p]
  /\ depSecrets' = [depSecrets EXCEPT ![d] = depSecrets[src]]
  /\ rollbackSource' = [rollbackSource EXCEPT ![d] = src]
  /\ active' = [active EXCEPT ![p] = d]
  /\ UNCHANGED <<current, currentSecret, secretVersions, usedVersions>>

\* Deploy/rollback succeeds only when all pinned versions are still available.
CompleteDeploy(d) ==
  LET p == depOwner[d]
  IN /\ depStatus[d] = "pending"
     /\ rollbackSource[d] = None
     /\ AllAvailable(p, depSecrets[d])
     /\ depStatus' = [depStatus EXCEPT ![d] = "succeeded"]
     /\ active' = [active EXCEPT ![p] = None]
     /\ current' = [current EXCEPT ![p] = d]
     /\ UNCHANGED <<depOwner, depSecrets, rollbackSource, currentSecret,
                    secretVersions, usedVersions>>

CompleteRollback(d) ==
  LET p == depOwner[d]
  IN /\ depStatus[d] = "pending"
     /\ rollbackSource[d] /= None
     /\ AllAvailable(p, depSecrets[d])
     /\ depStatus' = [depStatus EXCEPT ![d] = "succeeded"]
     /\ active' = [active EXCEPT ![p] = None]
     /\ current' = [current EXCEPT ![p] = d]
     /\ UNCHANGED <<depOwner, depSecrets, rollbackSource, currentSecret,
                    secretVersions, usedVersions>>

\* A missing version fails the deployment before any runtime side effects and
\* leaves the current deployment pointer unchanged.
FailDeploy(d) ==
  LET p == depOwner[d]
  IN /\ depStatus[d] = "pending"
     /\ ~AllAvailable(p, depSecrets[d])
     /\ depStatus' = [depStatus EXCEPT ![d] = "failed"]
     /\ active' = [active EXCEPT ![p] = None]
     /\ UNCHANGED <<depOwner, depSecrets, rollbackSource, current, currentSecret,
                    secretVersions, usedVersions>>

Next ==
  \/ \E p \in Projs, s \in Secrets, v \in Versions : SetSecret(p, s, v)
  \/ \E p \in Projs, s \in Secrets : RemoveSecret(p, s)
  \/ \E p \in Projs, d \in DepIds : Apply(p, d)
  \/ \E p \in Projs, src \in DepIds, d \in DepIds : CreateRollback(p, src, d)
  \/ \E d \in DepIds : CompleteDeploy(d)
  \/ \E d \in DepIds : CompleteRollback(d)
  \/ \E d \in DepIds : FailDeploy(d)

Spec == Init /\ [][Next]_vars

TypeOK ==
  /\ depStatus \in [DepIds -> Statuses]
  /\ depOwner \in [DepIds -> Projs \cup {None}]
  /\ depSecrets \in [DepIds -> [Secrets -> Versions \cup {None}]]
  /\ rollbackSource \in [DepIds -> DepIds \cup {None}]
  /\ active \in [Projs -> DepIds \cup {None}]
  /\ current \in [Projs -> DepIds \cup {None}]
  /\ currentSecret \in [Projs -> [Secrets -> Versions \cup {None}]]
  /\ secretVersions \in [Projs -> [Secrets -> SUBSET Versions]]
  /\ usedVersions \in SUBSET Versions

OnlyOneActivePerProject ==
  \A p \in Projs :
    /\ (active[p] /= None =>
          depOwner[active[p]] = p /\ depStatus[active[p]] = "pending")
    /\ \A d \in DepIds :
         depOwner[d] = p /\ depStatus[d] = "pending" => active[p] = d

CurrentIsSucceeded ==
  \A p \in Projs : current[p] /= None => depStatus[current[p]] = "succeeded"

CurrentOwnedByProject ==
  \A p \in Projs : current[p] /= None => depOwner[current[p]] = p

\* Current secret pointers refer to a version still present for that project.
SecretPointerAvailable ==
  \A p \in Projs, s \in Secrets :
    currentSecret[p][s] /= None =>
      currentSecret[p][s] \in secretVersions[p][s]

\* Removing a secret removes its current pointer and every version.
RemovedSecretHasNoVersions ==
  \A p \in Projs, s \in Secrets :
    currentSecret[p][s] = None => secretVersions[p][s] = {}

VersionsRecordedInRegistry ==
  \A p \in Projs, s \in Secrets :
    secretVersions[p][s] \subseteq usedVersions

\* Every created deployment has a complete, immutable version snapshot whose
\* versions were once created and never reused for a different value.
SnapshotsComplete ==
  \A d \in DepIds :
    depStatus[d] /= "none" =>
      \A s \in Secrets : depSecrets[d][s] \in Versions

SnapshotVersionsKnown ==
  \A d \in DepIds :
    depStatus[d] /= "none" =>
      \A s \in Secrets : depSecrets[d][s] \in usedVersions

RollbackPinsSourceSnapshot ==
  \A d \in DepIds :
    rollbackSource[d] /= None =>
      /\ depSecrets[d] = depSecrets[rollbackSource[d]]
      /\ depOwner[d] = depOwner[rollbackSource[d]]

\* A deployment snapshot is assigned once and never rewritten.
SnapshotsImmutable ==
  [][ \A d \in DepIds :
        depSecrets[d] /= EmptySecretMap => depSecrets'[d] = depSecrets[d] ]_vars

\* Rollback completion/failure never changes the current secret pointers.
RollbackKeepsCurrentSecrets ==
  [][ \A d \in DepIds :
        (CompleteRollback(d) \/ FailDeploy(d)) =>
          currentSecret' = currentSecret ]_vars

=============================================================================
