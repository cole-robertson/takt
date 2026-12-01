# Takt: Prior Art Review

This document reviews twelve scheduling, build, CI, and agent-queue systems against [DESIGN.md](../DESIGN.md). For each system: the problem it solved, the mechanism, what Takt should borrow, and what Takt should leave out. It ends with a one-page synthesis of what this literature means for Takt, including gaps and tensions in the current design.

---

## 1. Google Borg and Omega

**Primary sources:**
- Verma et al., *Large-scale cluster management at Google with Borg*, EuroSys 2015 ([DOI 10.1145/2741948.2741964](https://doi.org/10.1145/2741948.2741964))
- Schwarzkopf et al., *Omega: flexible, scalable schedulers for large compute clusters*, EuroSys 2013 ([PDF](http://eurosys2013.tudos.org/wp-content/uploads/2013/paper/Schwarzkopf.pdf))

**Problem solved:** Borg consolidated long-running services and batch jobs onto shared cells of tens of thousands of machines so machines stayed busy without letting batch work hurt production latency. Omega addressed the scaling and policy rigidity of a single monolithic scheduler by letting specialized schedulers run in parallel over shared cluster state.

**Mechanism:** Borg splits placement into two steps: *feasibility checking* (which machines satisfy hard constraints and have enough resources) and *scoring* (ranking feasible machines by package locality, bin packing vs spreading, and minimal preemption cost). To scale, Borg uses equivalence classes (scheduling one representative task per group) and relaxed randomization (sampling feasible machines instead of scoring all of them). When a high-priority task cannot fit, Borg preempts lower-priority tasks and picks the machine where preemption destroys the least work. Borg also distinguishes *allocs* (reserved resource envelopes) from actual usage, and reclaims unused slack for low-priority batch work. Omega replaces the monolithic scheduler with a central cell state and per-scheduler local copies synchronized via optimistic concurrency control (compare-and-swap transactions that abort and retry on conflict).

**What Takt should borrow:**
- The strict separation of *feasibility* (hard constraints and fit) from *scoring* (picking the fastest or warmest machine).
- Preemption scoring that minimizes wasted work (prefer pausing or killing the newest or cheapest lower-class job, not one that is 90% done).
- Package/environment locality in scoring: prefer a machine that already has the prepared environment and warm git objects.

**What Takt should not borrow:**
- Omega's multi-scheduler shared-state OCC architecture. Takt manages 2 to 20 machines from one coordinator; a single-process scheduler with SQLite has zero lock contention at this scale.
- Equivalence classes and relaxed randomization. Scoring every machine takes microseconds when there are fewer than a hundred machines.

---

## 2. Kubernetes Scheduler

**Primary sources:**
- [Kubernetes Scheduling Framework](https://kubernetes.io/docs/concepts/scheduling-eviction/scheduling-framework/)
- [Resource Bin Packing for Extended Resources](https://kubernetes.io/docs/concepts/scheduling-eviction/resource-bin-packing/)
- [Pod Priority and Preemption](https://kubernetes.io/docs/concepts/scheduling-eviction/pod-priority-preemption/)

**Problem solved:** Placing heterogeneous containerized workloads across a cluster with extensible policy rules, balancing utilization against resilience, and letting critical workloads displace lower-priority ones cleanly.

**Mechanism:** `kube-scheduler` runs a two-phase pipeline per pod: a synchronous *Scheduling Cycle* (`QueueSort`, `PreFilter`, `Filter`, `PreScore`, `Score`, `Reserve`) and an asynchronous *Binding Cycle*. `Filter` plugins enforce hard requirements (`NodeResourcesFit`, `NodeAffinity`, `TaintToleration`). `Score` plugins assign 0 to 100 points and combine them with weights (`ImageLocality`, `NodeResourcesBalancedAllocation`, or `NodeResourcesFit` with `MostAllocated` for bin packing vs `LeastAllocated` for spreading). When all nodes fail `Filter`, `PostFilter` runs preemption: it searches for a node where evicting lower-priority pods frees enough resources, starts graceful eviction, and nominates the high-priority pod to that node so another pod does not steal the freed slot.

**What Takt should borrow:**
- **Nomination on preemption.** When Takt pauses or kills lower-class jobs on a machine to make room for a `ship` job, it must immediately reserve ("nominate") that machine for the waiting `ship` job. Without nomination, a `check` job can grab the freed cores while the evicted job is still shutting down.
- **Explicit spread vs bin-pack choice.** For Takt's test runners, spreading (`LeastAllocated`) usually beats bin packing because tests burst CPU and disk I/O beyond their reservation; bin packing makes sense only when keeping one big machine free for large jobs.
- **Separate `Reserve` and `Bind` states.** Account for resources in memory the instant placement is decided, before the SSH launch completes, so two placements never race for the same machine.

**What Takt should not borrow:**
- The full 12-extension-point plugin framework. Takt wants to be readable in an afternoon; a small fixed pipeline (filter, score, nominate/preempt, reserve) is enough.
- Container-only assumptions (images, pods, Pod Disruption Budgets).

---

## 3. Slurm

**Primary sources:**
- [Slurm Multifactor Priority Plugin](https://slurm.schedmd.com/priority_multifactor.html)
- [Slurm Fair Tree Fairshare Algorithm](https://slurm.schedmd.com/fair_tree.html)
- [Slurm Scheduling Configuration Guide](https://slurm.schedmd.com/sched_config.html)

**Problem solved:** High-utilization batch scheduling on HPC clusters where large multi-node jobs wait behind running work, multiple users compete for capacity, and strict FIFO leaves expensive hardware idle.

**Mechanism:** Slurm computes a weighted multifactor priority from job age, fairshare, job size, partition, QOS, and trackable resources (TRES: CPU, RAM, GPU). Its default fairshare algorithm (Fair Tree) ranks sibling accounts by `shares / usage` top-down so an under-using group always outranks an over-using one. Its main scheduling loop runs in priority order, followed by **backfill scheduling** (`sched/backfill`): the highest-priority waiting job gets a projected start time (a reservation) based on running jobs' time limits, and lower-priority jobs may jump ahead only if their expected duration finishes before that reserved start time (or uses resources the reserved job does not need).

**What Takt should borrow:**
- **EASY backfill with reserved start times.** Hold a reservation on the best machine for the head-of-line `ship` (or aged `check`) job, and backfill smaller jobs only when their measured duration (plus a safety margin) fits before the running work finishes.
- **Age factor within a priority class.** Raising priority with wait time prevents starvation when continuous streams of small jobs or higher-scoring jobs arrive.
- **TRES-style multi-resource accounting** (cores, RAM, GPU memory tracked together per machine).

**What Takt should not borrow:**
- Hierarchical Fair Tree accounting across organizations and projects. Takt's first release is single-user / single-team with four priority classes; fairshare across agents is unnecessary complexity until multiple people share one coordinator.
- Relying on user-declared wall-clock limits for backfill. Humans and agents guess badly; Takt's measured per-job-kind durations are better inputs for backfill windows.

---

## 4. HTCondor (ClassAds Matchmaking)

**Primary sources:**
- Raman, Livny, Solomon, *Matchmaking: Distributed Resource Management for High Throughput Computing*, IEEE HPDC-7, 1998 ([HTCondor papers](https://htcondor.org/publications.html))
- [HTCondor Manual: Matchmaking with ClassAds](https://htcondor.readthedocs.io/en/latest/concepts-overview/matchmaking-with-classads.html)

**Problem solved:** Matching heterogeneous jobs to heterogeneous, intermittently available machines (such as desktop workstations across a campus) without a rigid central schema of machine types.

**Mechanism:** Both jobs and machines publish semi-structured attribute lists called *ClassAds*. Matching is symmetric: a job states `Requirements` (hard filter on machine attributes) and `Rank` (preference over machines), and a machine can also state `Requirements` (for example, "only run batch jobs when the keyboard has been idle for 15 minutes") and `Rank` (for example, "prefer owner's jobs"). A central matchmaker pairs compatible ads without knowing the meaning of domain-specific attributes.

**What Takt should borrow:**
- **Schema-free probed attributes (`features`).** Machines advertise what they have by running small probes; jobs require features by name. No central registry of hardware types is needed.
- **Machine-side policies (the symmetric half).** Right now `DESIGN.md` only has job-side `needs`. Allowing a machine to advertise a constraint (for example, "on battery: accept `ship` only" or "desktop active: cap cores at 16") fits Takt's heterogeneous mix of desktops and laptops naturally.

**What Takt should not borrow:**
- A full ClassAd expression language with three-valued logic (`TRUE`, `FALSE`, `UNDEFINED`) and arbitrary arithmetic expressions. Simple `needs` (resources + required features) plus measured-speed ranking covers Takt's needs with a fraction of the code.

---

## 5. Apache Mesos and Dominant Resource Fairness (DRF)

**Primary sources:**
- Hindman et al., *Mesos: A Platform for Fine-Grained Resource Sharing in the Data Center*, USENIX NSDI 2011 ([USENIX page](https://www.usenix.org/conference/nsdi11/mesos-platform-fine-grained-resource-sharing-data-center))
- Ghodsi et al., *Dominant Resource Fairness: Fair Allocation of Multiple Resource Types*, USENIX NSDI 2011 ([USENIX page](https://www.usenix.org/conference/nsdi11/dominant-resource-fairness-fair-allocation-multiple-resource-types))

**Problem solved:** Sharing a single physical cluster among distinct execution frameworks (Hadoop, Spark, MPI) that have different resource profiles (CPU-heavy vs RAM-heavy) without static partitioning.

**Mechanism:** Mesos uses two-level scheduling: a master makes *resource offers* (bundles of free CPU/RAM on specific machines) to framework schedulers, which accept or reject them. To decide which framework gets the next offer when resources are multi-dimensional, Mesos uses **Dominant Resource Fairness (DRF)**. Each user's *dominant share* is the maximum fraction they hold of any resource type (for example, 30% of cluster RAM vs 10% of cluster CPU gives a dominant share of 30%). DRF always offers resources to the user with the smallest dominant share, achieving sharing incentive, strategy-proofness, envy-freeness, and Pareto efficiency.

**What Takt should borrow:**
- **Awareness of multi-resource bottlenecks.** On a fleet like a Linux workstation + Mac mini + MacBook Air + Linux laptop, a single job can saturate RAM (14 GB) while leaving cores idle, or saturate GPU VRAM while leaving RAM idle. Tracking dominant resource pressure per machine helps explain *why* a job is waiting in `takt status`.

**What Takt should not borrow:**
- Two-level resource offers. As the Omega paper demonstrated, pessimistic resource offers hide global state and cause hoarding when multiple frameworks want scarce machines. Takt has one coordinator with full visibility.
- Full DRF allocation across agents in the first release. Priority classes (`ship` > `check` > `explore` > `idle`) are intentionally unfair: `ship` must beat `explore` even if `ship` already holds 80% of the fleet.

---

## 6. Sparrow

**Primary sources:**
- Ousterhout, Wendell, Zaharia, Stoica, *Sparrow: Distributed, Low Latency Scheduling*, ACM SOSP 2013 ([PDF](https://cs.stanford.edu/~matei/papers/2013/sosp_sparrow.pdf))

**Problem solved:** Scheduling millions of sub-second tasks per second across thousands of machines where a centralized scheduler would be a latency bottleneck.

**Mechanism:** Sparrow is decentralized and stateless. Using *batch sampling* (a generalization of the power of two choices), a scheduler submitting `m` tasks sends `2m` lightweight probes to random workers. Each worker puts a reservation at the back of its local queue; when a worker is actually ready to run a task, it calls back to the scheduler (*late binding*), which hands out the next unstarted task and cancels the unused probes. Late binding avoids head-of-line blocking behind a slow task on a busy worker.

**What Takt should borrow:**
- **Late binding (pulling work when a slot actually opens, not pre-assigning to per-machine queues).** Never assign a queued job to a specific machine until that machine is free to start it now. If the workstation finishes early, a job waiting for the Mac mini should immediately take the workstation instead of sitting in a per-machine queue. (Only a head-of-line backfill reservation needs a tentative target machine, and even that should be re-evaluated whenever any machine frees up.)

**What Takt should not borrow:**
- Decentralized random probing. Takt's jobs run for seconds to tens of minutes on a handful of machines; centralized exact state is faster, simpler, and avoids suboptimal random placement.

---

## 7. HashiCorp Nomad (and BSL 1.1)

**Primary sources:**
- [Nomad Scheduling Constraints](https://developer.hashicorp.com/nomad/docs/job-specification/constraint)
- [Nomad Preemption](https://developer.hashicorp.com/nomad/docs/schedulers/preemption)
- [HashiCorp BSL 1.1 Licensing FAQ](https://www.hashicorp.com/en/bsl) and [Developer BSL FAQ](https://developer.hashicorp.com/licensing/faq/bsl-faq)

**Problem solved:** Lightweight, single-binary cluster orchestration for both containerized and non-containerized (exec, raw_exec, Java) workloads across heterogeneous nodes, with simpler operations than Kubernetes.

**Mechanism:** Nomad uses a single Go binary acting as server and client, with optimistic concurrency (inspired by Omega) and distinct schedulers for service, batch, and system jobs. Jobs declare `constraint` blocks (hard filters on node attributes like OS, arch, kernel, custom metadata) and `affinity` blocks (soft scoring preferences). Preemption evicts lower-priority allocations when a higher-priority job cannot be placed, scoring candidate nodes to minimize the number and priority of evicted allocations.

**What BSL 1.1 means for a tool that installs or wraps Nomad:** In August 2023, HashiCorp moved Nomad from MPL 2.0 to the Business Source License 1.1 (which converts to MPL 2.0 four years after each release). Internal production use is free. However, BSL 1.1 forbids using Nomad to provide a commercial or competitive offering to third parties. Even if an open-source tool only *installs* Nomad on a user's own machines, any future hosted or commercial product built around it (or any user embedding it in a paid service) faces legal ambiguity and license risk, and redistributing Nomad inside a tool ties that tool's users to HashiCorp's terms. Building Takt's own small, permissively licensed Go scheduler avoids both the Nomad daemon/TLS/mTLS/Raft operational overhead and BSL 1.1 entanglement.

**What Takt should borrow:**
- Single static Go binary for both coordinator and worker (Takt already plans this).
- Clear split between hard `constraints` (must match) and soft `affinities` (prefer when available).
- Preemption scoring that minimizes the number and priority of evicted jobs.

**What Takt should not borrow:**
- Persistent worker daemons, Serf gossip, Raft consensus, and mTLS PKI. SSH-only transport is a major simplification for a personal or small-team fleet.
- BSL 1.1 licensing.

---

## 8. Bazel and BuildBuddy (Remote Execution and Action Caching)

**Primary sources:**
- [Bazel Remote Execution API v2 (REAPI)](https://github.com/bazelbuild/remote-apis) and [Buf protobuf docs](https://buf.build/bazelbuild/remote-apis/docs/build.bazel.remote.execution.v2)
- [Bazel Remote Caching](https://bazel.build/remote/caching)
- [BuildBuddy Documentation](https://www.buildbuddy.io/docs/)

**Problem solved:** Avoiding redundant compilation and test execution across developers and CI by turning build steps into pure, content-addressed functions whose outputs can be cached and shared remotely.

**Mechanism:** REAPI defines three gRPC services: Content-Addressable Storage (CAS), Action Cache (AC), and Execution. An *Action* hashes its command line, environment variables, platform properties, and input file tree digest into an *Action Digest*. Before running an action, the client calls `GetActionResult(digest)`; on a hit, it downloads outputs from CAS without running anything. BuildBuddy adds *in-flight action merging* (deduplicating identical concurrent requests before the first finishes) and remote worker pooling.

**What Takt should borrow:**
- **In-flight deduplication (action merging).** When two agents submit the exact same check on the same commit and environment while the first is queued or running, attach the second to the first run and push the result to both owners.
- **Explicit cache-key hygiene.** Bazel's lesson is that caching is only safe when the key covers *every* input that affects the result (command, git tree/commit, environment hash, target OS/arch if relevant, and relevant env vars) and excludes secrets. Also, a cached *failure* of a flaky test must not be served forever, and a user must be able to pass `--no-cache` when reproducing a flake.

**What Takt should not borrow:**
- Hermetic sandboxing and fine-grained CAS file-level action graphs. Takt runs arbitrary shell commands (Rails test suites, Xcode builds, Gradle) in git worktrees without rewriting a project's build system.

---

## 9. Buildkite Agent Queues

**Primary sources:**
- [Buildkite Agent Queues](https://buildkite.com/docs/agent/v3/queues)
- [Buildkite Agent Targeting and Priority](https://buildkite.com/docs/agent/v3/prioritization)

**Problem solved:** Routing heterogeneous CI jobs (macOS builds, GPU tests, deploy steps) to self-hosted machines across mixed environments without putting all build logic in one rigid cloud runner.

**Mechanism:** Self-hosted agents register with key-value `--tags` (with `queue=<name>` as the primary isolation tag) and an integer `--priority`. Pipeline steps declare `agents:` tag requirements and a step `priority`. Buildkite's dispatcher matches steps to agents whose tags satisfy the step's constraints, picking higher-priority jobs first. Notably, among agents with equal priority, Buildkite prefers the agent that most recently completed jobs successfully, naturally steering work away from unhealthy or degraded machines.

**What Takt should borrow:**
- **Health-weighted machine preference.** Buildkite's tie-breaker (preferring the machine that most recently succeeded) is a simple, effective defense against a silently broken machine (for example, a wedged Postgres container or full disk) swallowing jobs in a loop. Combined with Takt's failure-pattern detection, a machine that fails infrastructure checks twice in a row should enter a short cooldown/quarantine until a health probe passes.

**What Takt should not borrow:**
- Static manual queue names (`queue=mac-fast`, `queue=linux-big`) as the primary routing mechanism. Manual queues fragment capacity and go stale; Takt's resource + feature matching with measured speed is strictly better.

---

## 10. Merge Queues: Zuul, Uber SubmitQueue, GitHub Merge Queue

**Primary sources:**
- [Zuul Project Gating Documentation](https://zuul-ci.org/docs/zuul/latest/gating.html)
- Uber Engineering, *Bypassing Large Diffs in SubmitQueue* ([blog post](https://engineering.uber.com/bypassing-large-diffs-in-submitqueue/)) and Ananthanarayanan et al., *Keeping Master Green at Scale*, EuroSys 2019 ([DOI 10.1145/3302424.3303970](https://dl.acm.org/doi/10.1145/3302424.3303970))
- [GitHub Docs: Managing a Merge Queue](https://docs.github.com/en/repositories/configuring-branches-and-merges-in-your-repository/managing-a-merge-queue/managing-a-merge-queue)

**Problem solved:** Preventing the "green + green = red" semantic conflict problem on busy main branches while avoiding the throughput collapse of serial one-by-one testing.

**Mechanism:**
- **Zuul** pioneered *speculative dependent pipelines*: change 2 is tested on top of change 1 before change 1 finishes. If change 1 fails, change 1 is ejected and change 2's in-flight run is immediately cancelled and restarted on clean `main`.
- **Uber SubmitQueue** builds a *speculation tree* using predicted failure probabilities: for each queued change, it can speculate on both pass and fail branches in parallel, and can land smaller diffs out of order ahead of a slow "large diff" when the speculation tree proves safety.
- **GitHub Merge Queue** combines *speculative merge groups* with *batching* (testing N PRs together as one merge commit) and bisection/ejection on failure.

**What Takt should borrow (even though the merge queue itself stays a client):**
- **Job groups with fail-fast and cancellation cascades.** When a landing queue runs a batch or a speculative pipeline on Takt, it needs a first-class way to say "these jobs belong to group G; if job A fails or is superseded, cancel B and C immediately." `DESIGN.md` Principle 10 mentions cancelling when a cheaper job in the same group fails; making `group_id` and `supersede_key` first-class job properties gives any merge queue (and any agent pushing new commits) instant waste-stopping without building merge-queue logic into Takt itself.
- **Early failure cancellation for split runs.** In Chat with Work's current lander, `rest` and `system` run in parallel; if `rest` fails at minute 3, letting `system` burn another 7 minutes on the MacBook Air is pure waste unless Takt cancels the sibling job in the same group.

**What Takt should not borrow:**
- Putting git rebasing, batching, or speculation trees inside Takt's first release. Keeping the landing queue as a client of Takt in the `ship` class keeps Takt small and reusable across projects.

---

## 11. Flaky Test Detection and Quarantine / Test Impact Analysis

**Primary sources:**
- John Micco, *Flaky Tests at Google and How We Mitigate Them*, Google Testing Blog, May 2016 ([post](https://testing.googleblog.com/2016/05/flaky-tests-at-google-and-how-we.html))
- Machalica et al., *Predictive Test Selection*, Facebook / ICSE-SEIP 2019 ([arXiv:1810.05286](https://arxiv.org/abs/1810.05286))
- [Launchable Predictive Test Selection Docs](https://docs.launchableinc.com/reference/glossary#predictive-test-selection)

**Problem solved:** Flaky tests destroy trust in CI and cause cascading batch rejections (Google found 1.5% of all test runs were flaky and 16% of tests had some history of flakiness). Running the entire test suite for every small change wastes huge compute when only a tiny subset of tests can possibly fail.

**Mechanism:** Google mitigates flakes with automatic retries (rerunning only failed tests in isolation), statistical flake-rate tracking across runs, and automatic quarantine when a test's flake rate crosses a threshold so it stops blocking submissions while filing a bug for its owner. Facebook's Predictive Test Selection (and Launchable commercially) trains a model on historical commit diffs, file paths, and test outcomes to run only the subset of tests most likely to fail, cutting CI cost by 2x to 3x while catching over 99.9% of regressions, with full suites running asynchronously or on merge.

**What Takt should borrow:**
- **Separating infrastructure failures from test failures (already in Takt), plus structured exit/failure metadata.** Even though test-level quarantine is out of the first release, Takt should record per-machine failure rates by job kind. If `system-tests` fails 40% of the time on the MacBook Air and 2% of the time on the workstation, that is a *machine-job incompatibility*, not test flakiness, and Takt's placement history should automatically ban or heavily penalize that `(job_kind, machine)` pair.
- **Cheap-before-expensive ordering.** Without ML, Takt can support the 80% win of test impact analysis simply via job groups: run fast checks (lint, targeted unit tests) first, and only start the expensive full suite if they pass.

**What Takt should not borrow:**
- ML-based predictive test selection or language-specific test runners in the first release. Takt is language-agnostic and command-oriented.

---

## 12. Agent-Specific Schedulers and Queues (2025 to 2026)

**Primary sources:**
- `pgarrett-scripps/agent-job-scheduler` (`ajs`, Sep 2026): [GitHub](https://github.com/pgarrett-scripps/agent-job-scheduler)
- `AmirrezaYousefzadeh/agent-jobq` (`jobq`, Oct 2026): [GitHub](https://github.com/AmirrezaYousefzadeh/agent-jobq)
- `block/agent-task-queue` (Dec 2025 to Nov 2026): [GitHub](https://github.com/block/agent-task-queue)
- the author's earlier `agent-job` script: memory-gated `systemd-run --user --scope` wrapper in `agents-jobs.slice`.

**Problem solved:** Multiple coding agents (Claude Code, Codex, etc.) working in parallel on one workstation independently launch builds, test suites, and benchmarks, causing memory thrashing, OOM kills of agent sessions, and corrupted timings.

**Mechanism:**
- **`agent-job-scheduler` (`ajs`)**: Single-node Python daemon with an MCP server and CLI. Agents declare `--cpu`, `--mem`, `--gpu`, and optional `--exclusive` (which drains the machine, waits 10s for quiet, and reports whether outside processes interfered). Uses backfill with reserved start times and a live `ajs top` view showing declared vs actual usage plus outside load. Crucially, its MCP tool instructions tell agents: *"The scheduler queues work; it never vetoes it."* Without that explicit rule, LLM agents interpret "machine busy / queued" as a reason to abandon the task.
- **`agent-jobq` (`jobq`)**: Single-node Python daemon on Linux using systemd + cgroup v2. Because agents consistently over-declare or under-declare RAM and threads, `jobq` reserves declared resources only for the first 5 minutes and switches to *measured* usage after that. Instead of letting the OOM killer destroy hours of work, a 5-second memory guard freezes lower-priority CPU jobs via the cgroup v2 freezer and pushes their pages to swap via `memory.reclaim`, resuming them when RAM frees up. It also runs an idle-job watchdog (killing jobs that hold RAM with zero CPU for an hour) and publishes a declared-vs-peak-RAM table per project.
- **`block/agent-task-queue`**: Local MCP server with a default global serial queue plus named and hierarchical capacity-limited queues (`--queue-capacity=gradle=2`). `run_task` returns synchronously for short commands (<30s) and returns a handle for longer ones so agents do not block unnecessarily or re-run commands.
- **the author's earlier `agent-job`**: Uses Linux `MemAvailable` plus a 6 GB headroom check and cgroup PSI (`memory.pressure < 10`) before launching a `systemd-run --user --scope` unit in `agents-jobs.slice`, spacing starts by 20 seconds so a job can ramp up before the next checks memory.

**What Takt should borrow:**
- **From `ajs`:** The MCP skill rule ("Takt queues work, never vetoes it"), an `--exclusive` flag for timing/benchmark jobs, and showing *outside* (non-Takt) load alongside reserved capacity in `takt status`.
- **From `jobq`:** Learning actual peak RAM per job kind (and flagging over/under-declarations), using cgroup `memory.reclaim` when freezing a job on Linux so pausing actually frees RAM (plain `cgroup.freeze` does not release RAM!), and a zero-CPU-while-holding-RAM watchdog.
- **From `block/agent-task-queue`:** Short-command fast path (if a job finishes in a few seconds, return the result directly instead of forcing a second `wait` round trip).
- **From `agent-job`:** Checking cgroup PSI (`memory.pressure`) and actual `MemAvailable` as a safety floor in addition to reservations, because non-Takt processes (desktop apps, databases, agents themselves) consume real RAM.

**What Takt should not borrow:**
- Single-machine-only designs. None of `ajs`, `jobq`, `agent-task-queue`, or `agent-job` schedule across multiple heterogeneous machines over SSH, prepare remote environments, or ship git commits. That multi-machine gap is Takt's core differentiator.

---

## What This Means for Takt

Checking [DESIGN.md](../DESIGN.md) against the literature confirms that Takt's core bet is sound: a single-coordinator, SSH-only, Go-binary scheduler with HTCondor-style probed features, Slurm-style backfill, Kubernetes-style filter/score/preempt, and BuildBuddy-style in-flight deduplication fills a real gap that neither cluster orchestrators (too heavy, container-centric, or BSL-licensed) nor 2026 single-machine agent queues (local-only) cover.

However, the literature exposes **seven concrete gaps or mistakes** in the current design, especially around the tension between its two goals: **keeping every machine busy** and **spending zero cycles on work that cannot help**.

### 1. The core tension: utilization vs. zero wasted cycles

These two goals fight in three specific places that `DESIGN.md` does not yet resolve:

- **Preemption creates waste unless it is cheap.** Principle 3 says higher classes reclaim capacity from lower ones, and "How the queue keeps moving" says Takt will freeze (`cgroup.freeze` / `SIGSTOP`) or kill-and-requeue if memory is tight. Killing a `check` job 8 minutes into a 10-minute run to start a `ship` job wastes 8 machine-minutes. *Fix:* Borrow two ideas together: (a) from Borg/Nomad, score preemption victims by **least work already invested** (newest job first, not arbitrary lower-class job), and (b) from `agent-jobq`, on Linux pair `cgroup.freeze` with `memory.reclaim` (pushing frozen pages to swap) so memory-constrained preemption pauses instead of killing whenever swap is available.
- **Backfill and `idle` work can delay `ship` if durations are wrong.** Principle 9 fills every gap with backfill and `idle` jobs. Slurm's backfill works because jobs have hard wall-clock kills; Takt's measured durations have variance (and bimodal pass vs fail times). If a backfilled job overruns its estimate on the workstation, it either delays `ship` or gets killed (wasting its own cycles). *Fix:* Use the **p80 or p90** measured duration (not the median) when deciding whether a backfill job fits in a gap, and make `idle` jobs strictly freezeable/evictable with zero grace period.
- **Work that cannot help must die across machines, not just locally.** Principle 10 says to cancel superseded or already-failed group jobs. In a split CI run (`rest` + `system` on two machines), a failure in `rest` at minute 3 makes `system` useless immediately. *Fix:* Promote `group_id` (with `fail_fast: true`) and `supersede_key` (for example, `branch + job_kind`) to first-class Job fields in the first release. Without `group_id` and `supersede_key`, Takt cannot actually implement Principle 10.

### 2. Five specific things `DESIGN.md` misses or gets wrong

1. **Reservations alone ignore non-Takt processes (and agents lie about needs).** Principle 2 says "Reserve, don't guess" and rejects load-average snapshots. Reservations are necessary, but *pure* accounting breaks in two ways: (a) desktops, browsers, Postgres, and the agents themselves use RAM outside Takt, and (b) as `agent-jobq` found in practice, LLMs routinely guess wrong on `--mem` and `--cores`. *Fix:* Reserve by accounting **and** enforce a real-memory floor (`MemAvailable` + Linux PSI `memory.pressure`, as in `agent-job`), and automatically learn peak RAM per job kind from cgroup `memory.peak` to warn or override bad guesses.
2. **Preemption without nomination leaks slots.** `DESIGN.md` describes pausing/stopping lower-class jobs to free space, but does not mention Kubernetes-style *nomination*. Between sending `SIGSTOP`/`SIGTERM` and the machine reporting free capacity, another waiting job can steal the slot. *Fix:* Atomically reserve the freed capacity for the preempting job at the moment preemption is triggered.
3. **Cold-start and machine-specific failure blindness.** Principle 4 says placement prefers the machine that is fastest for a job kind, and Principle 10 says "never start work on a machine where its kind has timed out before." Two edge cases: (a) on day one there is no history, so a slow machine can still get a browser test unless a machine-side constraint or explicit feature (or a short probe budget) protects it; and (b) a machine that develops a transient fault (full disk, dead Docker/Postgres) will keep accepting and failing jobs if Takt only retries once without cooling down the machine. *Fix:* Borrow Buildkite's recency-of-success tie-breaker plus automatic machine cooldown after N consecutive infrastructure failures, and borrow HTCondor's machine-side constraints so a laptop can declare "no browser tests" or "lower core cap on battery" before history exists.
4. **Deduplication keys can cache stale or flaky results.** Principle 8 deduplicates on `command + commit + environment`. That misses two real hazards from Bazel/BuildBuddy: (a) environment variables or external state (like a remote API or database seed) can change the outcome, and (b) caching a *failed* run (or a flaky pass) traps an agent that is explicitly trying to re-verify a flake. *Fix:* From the first release, deduplicate **in-flight** jobs by default, cache **completed passes** only with a short TTL and an explicit `--no-cache` escape hatch, and never return a cached *failure* without telling the owner it was cached.
5. **Agent psychology in the MCP interface.** `ajs` documented a subtle failure mode: when a scheduler tells a coding agent "the machine is busy, your job is queued," LLMs often interpret that as a veto and stop or skip running tests. *Fix:* Put the explicit rule from `ajs` into Takt's installed skill and MCP tool descriptions ("Takt queues work; it never vetoes it; wait for the result instead of skipping verification"), and borrow `block/agent-task-queue`'s short-command fast path so 5-second checks do not waste an extra agent turn.

### Summary checklist for the first release

| Keep as designed | Add or adjust for the first release |
| :--- | :--- |
| Single Go binary, SSH-only, SQLite state | First-class `group_id` (fail-fast) and `supersede_key` on jobs |
| Probed features + measured per-machine speed | Machine-side constraints + cooldown on consecutive infra failures |
| Four priority classes + aging + backfill | Reservation + real `MemAvailable`/PSI floor; learn peak RAM |
| In-flight deduplication + push notifications | Nomination during preemption; least-work-lost victim scoring |
| Linux systemd scopes + macOS watcher | Linux `cgroup.freeze` + `memory.reclaim` to avoid killing work |
| Merge queue and flake quarantine stay outside the first release | Explicit "queues, never vetoes" rule in MCP skill; p80/p90 backfill window |
