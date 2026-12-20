# unpx

unpx manages agent skills across canonical stores, agent-specific installations, and ownership records.

## Language

**Adoption**:
The act of bringing an **Npx-Tracked Skill** or a **Canonical Untracked Skill** under unpx management.
_Avoid_: Import, except for the compatibility command name

**Adoption Candidate**:
An **Npx-Tracked Skill** or **Canonical Untracked Skill** available for adoption, identified by its scope, origin, and name.

**Remote Source Candidate**:
An exact-name skills.sh result or explicit GitHub source considered as the remote origin for a **Canonical Untracked Skill**.
_Avoid_: Canonical source, verified provenance

**Exact-Content Match**:
A **Remote Source Candidate** whose current skill content is identical to the local **Canonical Untracked Skill**. It does not establish historical provenance.
_Avoid_: Historical provenance, canonical-source proof

**Adoption Plan**:
The proposed scope, origin, content action, and ownership change for each selected **Adoption Candidate**.

**Adoption Result**:
The recorded outcome for one selected **Adoption Candidate**, including its content action, ownership result, and adopted, skipped, or failed status.

**Content Action**:
The canonical-content decision in an **Adoption Plan**: `exact`, `replace`, `preserve`, `unchanged`, or null when unresolved.

**Replacement Backup**:
The deterministic sibling backup of canonical content retained during remote replacement. Retry restores an interrupted backup before further mutation and deletes it only after final lock and content verification.

**Ownership Result**:
The state of unpx and npx ownership after an **Adoption** attempt, including whether recovery restored the prior state or left a **Dual-Tracked Skill**.

**Local Content Baseline**:
A record of the canonical skill's content at **Adoption** or later acknowledgment, used to distinguish later local changes from remote changes.

**Remote Content Baseline**:
A record of the selected remote skill's content at **Adoption** or later acknowledgment, used to identify later source changes.

**Local Drift**:
Canonical skill content that differs from its **Local Content Baseline**.

**Remote Update**:
Selected remote skill content that differs from its **Remote Content Baseline**.

**Content Conflict**:
A **Local Drift** and a **Remote Update** affecting the same adopted skill.

**Content Resolution**:
An explicit replace or preserve decision for a **Remote Update**, **Local Drift**, or **Content Conflict**. Replacement converges content baselines on the remote content; preservation acknowledges current local and remote content without replacing canonical files.

**Baseline Reconciliation**:
The process of establishing content baselines for an existing managed skill. Current content differences without trustworthy historical evidence require explicit **Content Resolution**.

**Preserved-Local Adoption**:
An **Adoption** that retains canonical content while recording its selected remote source and distinct **Local Content Baseline** and **Remote Content Baseline**.

**Agent-Specific Installation**:
A skill installation in an agent-specific directory rather than the **Canonical Store**.

**Agent-Copy Content Baseline**:
A record of an independent **Agent-Specific Installation**'s content at **Adoption** or later acknowledgment, used to identify **Agent-Copy Drift**. Links and junctions do not have separate content baselines.

**Agent-Copy Drift**:
An independent **Agent-Specific Installation** whose content differs from its **Agent-Copy Content Baseline**.

**Canonical Store**:
The global or project location that holds the primary copy of a skill.
_Avoid_: Agent-specific directory, external installation

**Canonical Untracked Skill**:
A valid skill in the **Canonical Store** that has no unpx or npx ownership record.
_Avoid_: Agent-only skill, external skill

**Dual-Tracked Skill**:
A skill that has both unpx and npx ownership records in the same scope.

**Npx-Tracked Skill**:
A skill with an entry in an npx skills ownership record.
_Avoid_: Imported skill

**Ownership Transfer**:
The replacement of an **Npx-Tracked Skill**'s npx ownership record with an unpx ownership record during **Adoption**. At least one ownership record remains throughout the transfer.
_Avoid_: Import, dual ownership as a final state

**Renamed Skill**:
A skill whose installed name differs from the original frontmatter name retained in its ownership metadata.
