---------------------------- MODULE Previews ----------------------------
\* Abstract model of preview deployments, secret copying, TTL expiry, and
\* cleanup. Preview projects live in a separate project namespace, derive from
\* a currently serving source deployment, and clean up without mutating their
\* source project.
EXTENDS Naturals, FiniteSets, TLC

CONSTANTS
  Projs,        \* source projects
  Previews,     \* preview project names
  Versions      \* finite set of content-addressed secret versions

None == "none"
All == Projs \cup Previews

VARIABLES
  live,           \* [All -> BOOLEAN]: containers running and routed
  deploying,      \* [Previews -> BOOLEAN]: preview deploy in flight
  previewOf,      \* [Previews -> Projs \cup {None}]
  expired,        \* [Previews -> BOOLEAN]: TTL has passed
  secretVersion,  \* [All -> Versions \cup {None}]
  versions,       \* [All -> SUBSET Versions]
  baseVersion,    \* [Previews -> Versions \cup {None}]: copied source version
  usedVersions    \* SUBSET Versions

vars == <<live, deploying, previewOf, expired, secretVersion, versions,
          baseVersion, usedVersions>>

Init ==
  /\ live = [p \in All |-> FALSE]
  /\ deploying = [p \in Previews |-> FALSE]
  /\ previewOf = [p \in Previews |-> None]
  /\ expired = [p \in Previews |-> FALSE]
  /\ secretVersion = [p \in All |-> None]
  /\ versions = [p \in All |-> {}]
  /\ baseVersion = [p \in Previews |-> None]
  /\ usedVersions = {}

\* Set or rotate a source project's secret. A content-addressed version is
\* immutable and preview copies keep their own version pointer.
SetSecret(p, v) ==
  /\ p \in Projs
  /\ v \notin versions[p]
  /\ secretVersion' = [secretVersion EXCEPT ![p] = v]
  /\ versions' = [versions EXCEPT ![p] = versions[p] \cup {v}]
  /\ usedVersions' = usedVersions \cup {v}
  /\ UNCHANGED <<live, deploying, previewOf, expired, baseVersion>>

DeploySource(p) ==
  /\ p \in Projs
  /\ secretVersion[p] /= None
  /\ live' = [live EXCEPT ![p] = TRUE]
  /\ UNCHANGED <<deploying, previewOf, expired, secretVersion, versions,
                 baseVersion, usedVersions>>

StopSource(p) ==
  /\ p \in Projs
  /\ live' = [live EXCEPT ![p] = FALSE]
  /\ UNCHANGED <<deploying, previewOf, expired, secretVersion, versions,
                 baseVersion, usedVersions>>

\* Create a preview from a serving source project. The preview is a distinct
\* project, copies the current secret version, and starts a pending deploy.
CreatePreview(q, p) ==
  /\ q \in Projs
  /\ p \in Previews
  /\ previewOf[p] = None
  /\ live[q]
  /\ secretVersion[q] /= None
  /\ previewOf' = [previewOf EXCEPT ![p] = q]
  /\ expired' = [expired EXCEPT ![p] = FALSE]
  /\ deploying' = [deploying EXCEPT ![p] = TRUE]
  /\ live' = [live EXCEPT ![p] = FALSE]
  /\ secretVersion' = [secretVersion EXCEPT ![p] = secretVersion[q]]
  /\ versions' = [versions EXCEPT ![p] = {secretVersion[q]}]
  /\ baseVersion' = [baseVersion EXCEPT ![p] = secretVersion[q]]
  /\ UNCHANGED <<usedVersions>>

PreviewDeploy(p) ==
  /\ p \in Previews
  /\ previewOf[p] /= None
  /\ deploying[p]
  /\ secretVersion[p] = baseVersion[p]
  /\ baseVersion[p] \in versions[p]
  /\ deploying' = [deploying EXCEPT ![p] = FALSE]
  /\ live' = [live EXCEPT ![p] = TRUE]
  /\ UNCHANGED <<previewOf, expired, secretVersion, versions, baseVersion,
                 usedVersions>>

ExpirePreview(p) ==
  /\ p \in Previews
  /\ previewOf[p] /= None
  /\ expired' = [expired EXCEPT ![p] = TRUE]
  /\ UNCHANGED <<live, deploying, previewOf, secretVersion, versions,
                 baseVersion, usedVersions>>

ClearPreviewSlot(p) ==
  /\ previewOf' = [previewOf EXCEPT ![p] = None]
  /\ expired' = [expired EXCEPT ![p] = FALSE]
  /\ deploying' = [deploying EXCEPT ![p] = FALSE]
  /\ live' = [live EXCEPT ![p] = FALSE]
  /\ secretVersion' = [secretVersion EXCEPT ![p] = None]
  /\ versions' = [versions EXCEPT ![p] = {}]
  /\ baseVersion' = [baseVersion EXCEPT ![p] = None]

\* Cleanup waits for any in-flight deploy to finish, matching Deployer.Down's
\* per-project lock, then removes only the preview project's state.
CleanupPreview(p) ==
  /\ p \in Previews
  /\ previewOf[p] /= None
  /\ expired[p]
  /\ ~deploying[p]
  /\ ClearPreviewSlot(p)
  /\ UNCHANGED <<usedVersions>>

\* Explicit preview rm works before expiry.
DeletePreview(p) ==
  /\ p \in Previews
  /\ previewOf[p] /= None
  /\ ~deploying[p]
  /\ ClearPreviewSlot(p)
  /\ UNCHANGED <<usedVersions>>

Next ==
  \/ \E p \in Projs, v \in Versions : SetSecret(p, v)
  \/ \E p \in Projs : DeploySource(p)
  \/ \E p \in Projs : StopSource(p)
  \/ \E q \in Projs, p \in Previews : CreatePreview(q, p)
  \/ \E p \in Previews : PreviewDeploy(p)
  \/ \E p \in Previews : ExpirePreview(p)
  \/ \E p \in Previews : CleanupPreview(p)
  \/ \E p \in Previews : DeletePreview(p)

Spec == Init /\ [][Next]_vars

\* Progress fairness for preview deploys and TTL cleanup.
ProgressFairness ==
  \A p \in Previews :
    /\ WF_vars(PreviewDeploy(p))
    /\ WF_vars(CleanupPreview(p))

LiveSpec == Spec /\ ProgressFairness

TypeOK ==
  /\ live \in [All -> BOOLEAN]
  /\ deploying \in [Previews -> BOOLEAN]
  /\ previewOf \in [Previews -> Projs \cup {None}]
  /\ expired \in [Previews -> BOOLEAN]
  /\ secretVersion \in [All -> Versions \cup {None}]
  /\ versions \in [All -> SUBSET Versions]
  /\ baseVersion \in [Previews -> Versions \cup {None}]
  /\ usedVersions \in SUBSET Versions

\* Preview slots are completely clean whenever not owned by a preview.
UnusedPreviewSlotClean ==
  \A p \in Previews :
    previewOf[p] = None =>
      /\ ~live[p]
      /\ ~deploying[p]
      /\ ~expired[p]
      /\ secretVersion[p] = None
      /\ versions[p] = {}
      /\ baseVersion[p] = None

\* An active preview keeps its copied secret version even after the source
\* secret is rotated.
PreviewSecretIsDetached ==
  \A p \in Previews :
    previewOf[p] /= None =>
      /\ secretVersion[p] /= None
      /\ secretVersion[p] = baseVersion[p]
      /\ secretVersion[p] \in versions[p]

PreviewDeployingNotLive ==
  \A p \in Previews :
    deploying[p] => previewOf[p] /= None /\ ~live[p]

PreviewNeedsSource ==
  \A p \in Previews :
    previewOf[p] /= None => previewOf[p] \in Projs

PreviewVersionRegistered ==
  \A p \in Previews :
    previewOf[p] /= None =>
      versions[p] \subseteq usedVersions

\* Transition properties: source secret rotation and source stop/down do not
\* rewrite or clear an active preview.
SourceRotationPreservesPreviews ==
  [][ \A p \in Projs, v \in Versions :
        SetSecret(p, v) =>
          \A q \in Previews :
            previewOf[q] = p =>
              /\ secretVersion'[q] = secretVersion[q]
              /\ versions'[q] = versions[q] ]_vars

SourceStopPreservesPreviews ==
  [][ \A p \in Projs :
        StopSource(p) =>
          \A q \in Previews :
            previewOf[q] = p =>
              /\ previewOf'[q] = previewOf[q]
              /\ live'[q] = live[q]
              /\ secretVersion'[q] = secretVersion[q] ]_vars

LeadsTo(A, B) == [](A => <>B)

PreviewCleanupFinishes ==
  \A p \in Previews :
    LeadsTo(previewOf[p] /= None /\ expired[p], previewOf[p] = None)

=============================================================================
