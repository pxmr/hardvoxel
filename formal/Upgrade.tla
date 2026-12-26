---------------------------- MODULE Upgrade ----------------------------
\* Abstract model of Hardvoxel's crash-safe installer transaction.
\*
\* A single upgrade moves from the previous release to the candidate release.
\* The installer records a durable transaction journal before mutating state,
\* backs up SQLite and Caddy before switching, and either commits the new
\* release or rolls back. A crash may happen between any two actions; recovery
\* completes cleanup for a committed transaction or restores the old release
\* for any interrupted transaction.
EXTENDS Naturals, FiniteSets, TLC

Old == "old"
New == "new"
None == "none"
Active == "active"
Idle == "idle"

Phases == {"staging", "staged", "backed_up", "switching", "starting", "committed"}

VARIABLES
  current,         \* "old" or "new" current release
  journal,         \* phase recorded in the durable transaction journal
  candidatePresent,\* whether the staged candidate release directory exists
  caddy,           \* installed Caddy binary: "old" or "new"
  caddyBackup,     \* "old" if caddy.previous exists, else "none"
  state,           \* SQLite data state: "old" or "new"
  backup,          \* state backup: "old" if a completed backup exists
  daemon,          \* "stopped", "old", or "new"
  newHealthy,      \* whether the candidate daemon became healthy
  installer        \* "idle" or "active"

vars == <<current, journal, candidatePresent, caddy, caddyBackup, state,
          backup, daemon, newHealthy, installer>>

Init ==
  /\ current = Old
  /\ journal = None
  /\ candidatePresent = FALSE
  /\ caddy = Old
  /\ caddyBackup = None
  /\ state = Old
  /\ backup = None
  /\ daemon = Old
  /\ newHealthy = FALSE
  /\ installer = Idle

\* Start an upgrade from a settled old installation.
BeginUpgrade ==
  /\ installer = Idle
  /\ current = Old
  /\ journal = None
  /\ candidatePresent = FALSE
  /\ caddy = Old
  /\ caddyBackup = None
  /\ state = Old
  /\ backup = None
  /\ daemon = Old
  /\ journal' = "staging"
  /\ installer' = Active
  /\ UNCHANGED <<current, candidatePresent, caddy, caddyBackup, state,
                 backup, daemon, newHealthy>>

\* Stage the candidate release directory.
StageRelease ==
  /\ installer = Active
  /\ journal = "staging"
  /\ candidatePresent = FALSE
  /\ candidatePresent' = TRUE
  /\ journal' = "staged"
  /\ UNCHANGED <<current, caddy, caddyBackup, state, backup, daemon,
                 newHealthy, installer>>

\* Optionally upgrade the Caddy binary and retain caddy.previous.
UpgradeCaddy ==
  /\ installer = Active
  /\ journal = "staged"
  /\ caddy = Old
  /\ caddyBackup = None
  /\ caddy' = New
  /\ caddyBackup' = Old
  /\ UNCHANGED <<current, journal, candidatePresent, state, backup, daemon,
                 newHealthy, installer>>

\* Stop only the daemon; applications and Caddy ingress keep running.
StopDaemon ==
  /\ installer = Active
  /\ journal = "staged"
  /\ daemon = Old
  /\ daemon' = "stopped"
  /\ UNCHANGED <<current, journal, candidatePresent, caddy, caddyBackup,
                 state, backup, newHealthy, installer>>

\* Back up SQLite before the candidate can mutate state.
BackupState ==
  /\ installer = Active
  /\ journal = "staged"
  /\ daemon = "stopped"
  /\ state = Old
  /\ backup = None
  /\ backup' = Old
  /\ journal' = "backed_up"
  /\ UNCHANGED <<current, candidatePresent, caddy, caddyBackup, state,
                 daemon, newHealthy, installer>>

\* Switch current and wrappers to the candidate release.
SwitchRelease ==
  /\ installer = Active
  /\ journal = "backed_up"
  /\ current = Old
  /\ candidatePresent = TRUE
  /\ daemon = "stopped"
  /\ current' = New
  /\ journal' = "switching"
  /\ UNCHANGED <<candidatePresent, caddy, caddyBackup, state, backup,
                 daemon, newHealthy, installer>>

PrepareStart ==
  /\ installer = Active
  /\ journal = "switching"
  /\ current = New
  /\ journal' = "starting"
  /\ UNCHANGED <<current, candidatePresent, caddy, caddyBackup, state,
                 backup, daemon, newHealthy, installer>>

\* Start the candidate daemon. It may migrate state and may or may not pass
\* its health check.
StartNewDaemon ==
  /\ installer = Active
  /\ journal = "starting"
  /\ current = New
  /\ daemon = "stopped"
  /\ backup = Old
  /\ daemon' = New
  /\ state' = New
  /\ newHealthy' \in BOOLEAN
  /\ UNCHANGED <<current, journal, candidatePresent, caddy, caddyBackup,
                 backup, installer>>

\* The candidate passed its health check; mark the transaction committed.
Commit ==
  /\ installer = Active
  /\ journal = "starting"
  /\ current = New
  /\ daemon = New
  /\ newHealthy = TRUE
  /\ journal' = "committed"
  /\ UNCHANGED <<current, candidatePresent, caddy, caddyBackup, state,
                 backup, daemon, newHealthy, installer>>

\* After commit, cleanup is idempotent and the transaction ends.
Finalize ==
  /\ installer = Active
  /\ journal = "committed"
  /\ current = New
  /\ daemon = New
  /\ newHealthy = TRUE
  /\ journal' = None
  /\ caddyBackup' = None
  /\ installer' = Idle
  /\ UNCHANGED <<current, candidatePresent, caddy, state, backup, daemon,
                 newHealthy>>

\* An in-process error rolls back the entire transaction.
RollbackInProcess ==
  /\ installer = Active
  /\ journal \in {"staging", "staged", "backed_up", "switching", "starting"}
  /\ current' = Old
  /\ journal' = None
  /\ candidatePresent' = FALSE
  /\ caddy' = Old
  /\ caddyBackup' = None
  /\ state' = Old
  /\ backup' = None
  /\ daemon' = Old
  /\ newHealthy' = FALSE
  /\ installer' = Idle

\* The installer process dies without running its in-process rollback.
Crash ==
  /\ installer = Active
  /\ installer' = Idle
  /\ UNCHANGED <<current, journal, candidatePresent, caddy, caddyBackup,
                 state, backup, daemon, newHealthy>>

\* Recovery for an interrupted uncommitted upgrade: restore Caddy backup,
\* state backup, previous release, and previous daemon.
RecoverRollback ==
  /\ installer = Idle
  /\ journal /= None
  /\ journal /= "committed"
  /\ current' = Old
  /\ journal' = None
  /\ candidatePresent' = FALSE
  /\ caddy' = Old
  /\ caddyBackup' = None
  /\ state' = Old
  /\ backup' = None
  /\ daemon' = Old
  /\ newHealthy' = FALSE
  /\ installer' = Idle

\* Recovery for a committed transaction only finishes cleanup.
RecoverCommitted ==
  /\ installer = Idle
  /\ journal = "committed"
  /\ current = New
  /\ daemon = New
  /\ newHealthy = TRUE
  /\ journal' = None
  /\ caddyBackup' = None
  /\ installer' = Idle
  /\ UNCHANGED <<current, candidatePresent, caddy, state, backup, daemon,
                 newHealthy>>

\* Allow another independent upgrade after a completed cycle.
NewCycle ==
  /\ installer = Idle
  /\ journal = None
  /\ current = New
  /\ current' = Old
  /\ candidatePresent' = FALSE
  /\ caddy' = Old
  /\ caddyBackup' = None
  /\ state' = Old
  /\ backup' = None
  /\ daemon' = Old
  /\ newHealthy' = FALSE
  /\ UNCHANGED <<journal, installer>>

Next ==
  \/ BeginUpgrade
  \/ StageRelease
  \/ UpgradeCaddy
  \/ StopDaemon
  \/ BackupState
  \/ SwitchRelease
  \/ PrepareStart
  \/ StartNewDaemon
  \/ Commit
  \/ Finalize
  \/ RollbackInProcess
  \/ Crash
  \/ RecoverRollback
  \/ RecoverCommitted
  \/ NewCycle

Spec == Init /\ [][Next]_vars
LiveSpec == Spec /\ WF_vars(RecoverRollback) /\ WF_vars(RecoverCommitted)

TypeOK ==
  /\ current \in {Old, New}
  /\ journal \in {None} \cup Phases
  /\ candidatePresent \in BOOLEAN
  /\ caddy \in {Old, New}
  /\ caddyBackup \in {None, Old}
  /\ state \in {Old, New}
  /\ backup \in {None, Old}
  /\ daemon \in {"stopped", Old, New}
  /\ newHealthy \in BOOLEAN
  /\ installer \in {Idle, Active}

StoppedOnlyDuringTransaction ==
  daemon = "stopped" => journal /= None

CandidateExistsForNew ==
  current = New => candidatePresent

CaddyBackupTracksChange ==
  caddyBackup = Old => caddy = New

NewStateRequiresBackup ==
  state = New => backup = Old

NewDaemonRequiresBackup ==
  daemon = New => backup = Old

CommittedJournal ==
  journal = "committed" =>
    /\ current = New
    /\ state = New
    /\ daemon = New
    /\ newHealthy = TRUE
    /\ backup = Old

SettledOld ==
  journal = None /\ current = Old =>
    /\ installer = Idle
    /\ candidatePresent = FALSE
    /\ caddy = Old
    /\ caddyBackup = None
    /\ state = Old
    /\ backup = None
    /\ daemon = Old
    /\ newHealthy = FALSE

SettledNew ==
  journal = None /\ current = New =>
    /\ installer = Idle
    /\ candidatePresent = TRUE
    /\ caddyBackup = None
    /\ state = New
    /\ backup = Old
    /\ daemon = New
    /\ newHealthy = TRUE

TransactionRecoveryConverges ==
  []( (installer = Idle /\ journal /= None) => <> (journal = None) )

=============================================================================
