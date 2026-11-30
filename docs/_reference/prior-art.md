---
layout: default
title: Prior Art
nav_order: 2
description: What Takt borrows from HTCondor, Slurm, Borg, Kubernetes, Nomad, Bazel, Zuul, and 2025-2026 agent queues, and what it leaves out.
---

# Prior Art

Takt is built on well-tested ideas from cluster scheduling, HPC, build systems, and merge queues, scaled down to a personal or small-team fleet of 2 to 20 machines over SSH.

| System | Primary source | What Takt borrows | What Takt leaves out |
| :--- | :--- | :--- | :--- |
| **HTCondor** | [Matchmaking with ClassAds](https://htcondor.readthedocs.io/en/latest/concepts-overview/matchmaking-with-classads.html) (Raman, Livny, Solomon, HPDC 1998) | Schema-free probed machine features and symmetric machine-side constraints (`deny_features`, `max_cores`, `min_priority`) | Full three-valued ClassAd expression language |
| **Slurm** | [Multifactor Priority](https://slurm.schedmd.com/priority_multifactor.html), [Fair Tree](https://slurm.schedmd.com/fair_tree.html) | EASY backfill around reserved head-of-line jobs, multi-resource accounting, priority aging | Multi-org Fair Tree accounting; user-guessed wall limits (Takt uses measured p80 durations) |
| **Google Borg & Omega** | [Borg (EuroSys 2015)](https://doi.org/10.1145/2741948.2741964), [Omega (EuroSys 2013)](http://eurosys2013.tudos.org/wp-content/uploads/2013/paper/Schwarzkopf.pdf) | Strict feasibility vs scoring split, environment locality, least-work-lost preemption scoring | Multi-scheduler shared-state OCC (one SQLite coordinator handles < 100 hosts easily) |
| **Kubernetes** | [Scheduling Framework](https://kubernetes.io/docs/concepts/scheduling-eviction/scheduling-framework/), [Preemption](https://kubernetes.io/docs/concepts/scheduling-eviction/pod-priority-preemption/) | Atomic slot nomination during preemption, separate reserve/bind accounting, spread scoring | Containers, pods, 12-stage plugin framework |
| **HashiCorp Nomad** | [Constraints](https://developer.hashicorp.com/nomad/docs/job-specification/constraint), [Preemption](https://developer.hashicorp.com/nomad/docs/schedulers/preemption), [BSL 1.1 FAQ](https://www.hashicorp.com/en/bsl) | Single static Go binary, workers that dial in, hard constraints vs soft preferences, spread | Raft, Serf, a certificate authority, placement by declared asks, BSL 1.1 licensing |
| **Apache Mesos & DRF** | [Mesos (NSDI 2011)](https://www.usenix.org/conference/nsdi11/mesos-platform-fine-grained-resource-sharing-data-center), [DRF (NSDI 2011)](https://www.usenix.org/conference/nsdi11/dominant-resource-fairness-fair-allocation-multiple-resource-types) | Multi-resource bottleneck visibility (cores vs RAM vs GPU VRAM) | Two-level pessimistic resource offers |
| **Sparrow** | [Sparrow (SOSP 2013)](https://cs.stanford.edu/~matei/papers/2013/sosp_sparrow.pdf) | Late binding (never pre-assign waiting jobs to per-machine queues) | Decentralized random probing |
| **Bazel & BuildBuddy** | [Remote Execution API v2](https://github.com/bazelbuild/remote-apis), [BuildBuddy Docs](https://www.buildbuddy.io/docs/) | In-flight action merging (deduplication), cache-key hygiene with `--no-cache` opt-out | Hermetic CAS sandboxing and build-graph rewrites |
| **Buildkite** | [Agent Queues](https://buildkite.com/docs/agent/v3/queues), [Prioritization](https://buildkite.com/docs/agent/v3/prioritization) | Recency-of-success tie-breaker steering work away from unhealthy machines | Static manual queue names |
| **Zuul, Uber SubmitQueue, GitHub Merge Queue** | [Zuul Gating](https://zuul-ci.org/docs/zuul/latest/gating.html), [SubmitQueue](https://engineering.uber.com/bypassing-large-diffs-in-submitqueue/), [GitHub Merge Queue](https://docs.github.com/en/repositories/configuring-branches-and-merges-in-your-repository/managing-a-merge-queue/managing-a-merge-queue) | First-class `group_id` fail-fast and `supersede_key` cancellation cascades | Keeping git rebasing and speculation trees inside the scheduler (merge queues stay clients at `ship` priority) |
| **Google Flaky Tests & Predictive Test Selection** | [Flaky Tests at Google](https://testing.googleblog.com/2016/05/flaky-tests-at-google-and-how-we.html), [Machalica et al.](https://arxiv.org/abs/1810.05286) | Separating infrastructure failures from test failures; per-machine failure tracking | Language-specific ML test selection |
| **2025-2026 Agent Queues** | [`agent-job-scheduler`](https://github.com/pgarrett-scripps/agent-job-scheduler), [`agent-jobq`](https://github.com/AmirrezaYousefzadeh/agent-jobq), [`block/agent-task-queue`](https://github.com/block/agent-task-queue) | "Queues, never vetoes" MCP rule, `--exclusive`, Linux `cgroup.freeze` + `memory.reclaim`, learned peak RAM, short-command fast path | Single-machine-only scope (Takt schedules across all your machines over SSH) |
