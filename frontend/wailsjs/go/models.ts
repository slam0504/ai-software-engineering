export namespace contract {
	
	export class Binding {
	    kind: string;
	    ref: string;
	    digest: string;
	
	    static createFrom(source: any = {}) {
	        return new Binding(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.kind = source["kind"];
	        this.ref = source["ref"];
	        this.digest = source["digest"];
	    }
	}
	export class Usage {
	    input_tokens: number;
	    output_tokens: number;
	    cached_input_tokens?: number;
	
	    static createFrom(source: any = {}) {
	        return new Usage(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.input_tokens = source["input_tokens"];
	        this.output_tokens = source["output_tokens"];
	        this.cached_input_tokens = source["cached_input_tokens"];
	    }
	}
	export class Envelope {
	    event_id: string;
	    ts: string;
	    provider: string;
	    session_id?: string;
	    role?: string;
	    task_id?: string;
	    kind: string;
	    text?: string;
	    thinking?: string;
	    is_error?: boolean;
	    cost_usd?: number;
	    usage?: Usage;
	    usage_semantics?: string;
	    state?: string;
	    error?: string;
	    raw?: number[];
	    scope?: string;
	    bindings?: Binding[];
	    payload?: number[];
	    correlation_id?: string;
	    purpose?: string;
	    workspace_session_id?: string;
	
	    static createFrom(source: any = {}) {
	        return new Envelope(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.event_id = source["event_id"];
	        this.ts = source["ts"];
	        this.provider = source["provider"];
	        this.session_id = source["session_id"];
	        this.role = source["role"];
	        this.task_id = source["task_id"];
	        this.kind = source["kind"];
	        this.text = source["text"];
	        this.thinking = source["thinking"];
	        this.is_error = source["is_error"];
	        this.cost_usd = source["cost_usd"];
	        this.usage = this.convertValues(source["usage"], Usage);
	        this.usage_semantics = source["usage_semantics"];
	        this.state = source["state"];
	        this.error = source["error"];
	        this.raw = source["raw"];
	        this.scope = source["scope"];
	        this.bindings = this.convertValues(source["bindings"], Binding);
	        this.payload = source["payload"];
	        this.correlation_id = source["correlation_id"];
	        this.purpose = source["purpose"];
	        this.workspace_session_id = source["workspace_session_id"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}

}

export namespace escalation {
	
	export class Item {
	    _type: string;
	    escalation_id: string;
	    condition_key: string;
	    occurrence: number;
	    source: string;
	    source_ref: string;
	    block_scope: string;
	    hard: boolean;
	    summary: string;
	    created_at: string;
	
	    static createFrom(source: any = {}) {
	        return new Item(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this._type = source["_type"];
	        this.escalation_id = source["escalation_id"];
	        this.condition_key = source["condition_key"];
	        this.occurrence = source["occurrence"];
	        this.source = source["source"];
	        this.source_ref = source["source_ref"];
	        this.block_scope = source["block_scope"];
	        this.hard = source["hard"];
	        this.summary = source["summary"];
	        this.created_at = source["created_at"];
	    }
	}
	export class Entry {
	    Item: Item;
	    State: string;
	
	    static createFrom(source: any = {}) {
	        return new Entry(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.Item = this.convertValues(source["Item"], Item);
	        this.State = source["State"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}

}

export namespace evidence {
	
	export class EvidenceRun {
	    evidence_id: string;
	    kind: string;
	    source: string;
	    base_commit: string;
	    test_commit: string;
	    oracle_surface_digest: string;
	    mutation_digest?: string;
	    command: plan.Command;
	    cwd: string;
	    started_at: string;
	    finished_at: string;
	    exit_code: number;
	    expected_failure: plan.ExpectedFailure;
	    observed_failure: string;
	    stdout_digest: string;
	    stderr_digest: string;
	    recording_ref: string;
	    runner_version: string;
	    result: string;
	
	    static createFrom(source: any = {}) {
	        return new EvidenceRun(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.evidence_id = source["evidence_id"];
	        this.kind = source["kind"];
	        this.source = source["source"];
	        this.base_commit = source["base_commit"];
	        this.test_commit = source["test_commit"];
	        this.oracle_surface_digest = source["oracle_surface_digest"];
	        this.mutation_digest = source["mutation_digest"];
	        this.command = this.convertValues(source["command"], plan.Command);
	        this.cwd = source["cwd"];
	        this.started_at = source["started_at"];
	        this.finished_at = source["finished_at"];
	        this.exit_code = source["exit_code"];
	        this.expected_failure = this.convertValues(source["expected_failure"], plan.ExpectedFailure);
	        this.observed_failure = source["observed_failure"];
	        this.stdout_digest = source["stdout_digest"];
	        this.stderr_digest = source["stderr_digest"];
	        this.recording_ref = source["recording_ref"];
	        this.runner_version = source["runner_version"];
	        this.result = source["result"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}

}

export namespace gate {
	
	export class Approver {
	    id: string;
	    method: string;
	
	    static createFrom(source: any = {}) {
	        return new Approver(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.id = source["id"];
	        this.method = source["method"];
	    }
	}
	export class Binding {
	    kind: string;
	    role?: string;
	    ref: string;
	    digest: string;
	
	    static createFrom(source: any = {}) {
	        return new Binding(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.kind = source["kind"];
	        this.role = source["role"];
	        this.ref = source["ref"];
	        this.digest = source["digest"];
	    }
	}
	export class RiskSelection {
	    TaskID: string;
	    SelectedRiskTier: string;
	    OverrideReason: string;
	
	    static createFrom(source: any = {}) {
	        return new RiskSelection(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.TaskID = source["TaskID"];
	        this.SelectedRiskTier = source["SelectedRiskTier"];
	        this.OverrideReason = source["OverrideReason"];
	    }
	}

}

export namespace main {

	export class AdmissionUsageWarningDTO {
	    metric: string;
	    status: string;
	    current: number;
	    threshold: number;
	    message: string;

	    static createFrom(source: any = {}) {
	        return new AdmissionUsageWarningDTO(source);
	    }

	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.metric = source["metric"];
	        this.status = source["status"];
	        this.current = source["current"];
	        this.threshold = source["threshold"];
	        this.message = source["message"];
	    }
	}
	export class AdmissionUsageDTO {
	    cpu_percent: number;
	    cpu_status: string;
	    rss_bytes: number;
	    rss_status: string;
	    source?: string;
	    warnings?: AdmissionUsageWarningDTO[];
	    unknown_metrics?: string[];
	    partial_metrics?: string[];
	    evaluated_at?: string;

	    static createFrom(source: any = {}) {
	        return new AdmissionUsageDTO(source);
	    }

	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.cpu_percent = source["cpu_percent"];
	        this.cpu_status = source["cpu_status"];
	        this.rss_bytes = source["rss_bytes"];
	        this.rss_status = source["rss_status"];
	        this.source = source["source"];
	        this.warnings = this.convertValues(source["warnings"], AdmissionUsageWarningDTO);
	        this.unknown_metrics = source["unknown_metrics"];
	        this.partial_metrics = source["partial_metrics"];
	        this.evaluated_at = source["evaluated_at"];
	    }

		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && typeof a.slice === 'function') {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class AdmissionSnapshotDTO {
	    active_by_provider: Record<string, number>;
	    parked_by_provider: Record<string, number>;
	    active_evidence_slots: number;
	    last_usage?: AdmissionUsageDTO;

	    static createFrom(source: any = {}) {
	        return new AdmissionSnapshotDTO(source);
	    }

	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.active_by_provider = source["active_by_provider"];
	        this.parked_by_provider = source["parked_by_provider"];
	        this.active_evidence_slots = source["active_evidence_slots"];
	        this.last_usage = this.convertValues(source["last_usage"], AdmissionUsageDTO);
	    }

		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && typeof a.slice === 'function') {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class AuditVerifyResultDTO {
	    valid: boolean;
	    total_lines: number;
	    legacy_lines: number;
	    chained_lines: number;
	    first_chained_line: number;
	    last_seq: number;
	    last_hash: string;
	    error?: string;

	    static createFrom(source: any = {}) {
	        return new AuditVerifyResultDTO(source);
	    }

	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.valid = source["valid"];
	        this.total_lines = source["total_lines"];
	        this.legacy_lines = source["legacy_lines"];
	        this.chained_lines = source["chained_lines"];
	        this.first_chained_line = source["first_chained_line"];
	        this.last_seq = source["last_seq"];
	        this.last_hash = source["last_hash"];
	        this.error = source["error"];
	    }
	}
	export class CommitInfo {
	    oid: string;
	    subject: string;
	
	    static createFrom(source: any = {}) {
	        return new CommitInfo(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.oid = source["oid"];
	        this.subject = source["subject"];
	    }
	}
	export class BumpToken {
	    plan_rel: string;
	    old: string;
	    head: string;
	    buffer_digest: string;
	
	    static createFrom(source: any = {}) {
	        return new BumpToken(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.plan_rel = source["plan_rel"];
	        this.old = source["old"];
	        this.head = source["head"];
	        this.buffer_digest = source["buffer_digest"];
	    }
	}
	export class BumpPreview {
	    token: BumpToken;
	    old: string;
	    head: string;
	    commits: CommitInfo[];
	    touched_files: string[];
	    no_bump_needed: boolean;
	
	    static createFrom(source: any = {}) {
	        return new BumpPreview(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.token = this.convertValues(source["token"], BumpToken);
	        this.old = source["old"];
	        this.head = source["head"];
	        this.commits = this.convertValues(source["commits"], CommitInfo);
	        this.touched_files = source["touched_files"];
	        this.no_bump_needed = source["no_bump_needed"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	
	export class FileNode {
	    name: string;
	    path: string;
	    isDir: boolean;
	
	    static createFrom(source: any = {}) {
	        return new FileNode(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.name = source["name"];
	        this.path = source["path"];
	        this.isDir = source["isDir"];
	    }
	}
	export class Gate3CheckItemDTO {
	    context: string;
	    run_name?: string;
	    run_id?: number;
	    head_sha?: string;
	    status: string;
	    conclusion?: string;
	
	    static createFrom(source: any = {}) {
	        return new Gate3CheckItemDTO(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.context = source["context"];
	        this.run_name = source["run_name"];
	        this.run_id = source["run_id"];
	        this.head_sha = source["head_sha"];
	        this.status = source["status"];
	        this.conclusion = source["conclusion"];
	    }
	}
	export class Gate3PRInputDTO {
	    task_run_id: string;
	    owner?: string;
	    repo?: string;
	    head_branch: string;
	    base_branch: string;
	    title?: string;
	    body?: string;
	
	    static createFrom(source: any = {}) {
	        return new Gate3PRInputDTO(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.task_run_id = source["task_run_id"];
	        this.owner = source["owner"];
	        this.repo = source["repo"];
	        this.head_branch = source["head_branch"];
	        this.base_branch = source["base_branch"];
	        this.title = source["title"];
	        this.body = source["body"];
	    }
	}
	export class Gate3PRResultDTO {
	    owner: string;
	    repo: string;
	    pr_number: number;
	    head_oid: string;
	    base_oid: string;
	    state: string;
	
	    static createFrom(source: any = {}) {
	        return new Gate3PRResultDTO(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.owner = source["owner"];
	        this.repo = source["repo"];
	        this.pr_number = source["pr_number"];
	        this.head_oid = source["head_oid"];
	        this.base_oid = source["base_oid"];
	        this.state = source["state"];
	    }
	}
	export class ImplementationEvidenceDTO {
	    schema_version: number;
	    evidence_id: string;
	    task_run_id: string;
	    kind: string;
	    plan_commit: string;
	    base_commit: string;
	    head_commit: string;
	    executable: string;
	    argv: string[];
	    cwd: string;
	    exit_code: number;
	    stdout_digest: string;
	    stderr_digest: string;
	    started_at: string;
	    finished_at: string;
	    result: string;
	
	    static createFrom(source: any = {}) {
	        return new ImplementationEvidenceDTO(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.schema_version = source["schema_version"];
	        this.evidence_id = source["evidence_id"];
	        this.task_run_id = source["task_run_id"];
	        this.kind = source["kind"];
	        this.plan_commit = source["plan_commit"];
	        this.base_commit = source["base_commit"];
	        this.head_commit = source["head_commit"];
	        this.executable = source["executable"];
	        this.argv = source["argv"];
	        this.cwd = source["cwd"];
	        this.exit_code = source["exit_code"];
	        this.stdout_digest = source["stdout_digest"];
	        this.stderr_digest = source["stderr_digest"];
	        this.started_at = source["started_at"];
	        this.finished_at = source["finished_at"];
	        this.result = source["result"];
	    }
	}
	export class Gate3ReviewItemDTO {
	    reviewer_login: string;
	    permission: string;
	    review_id: number;
	    state: string;
	    reviewed_head_sha: string;
	    submitted_at: string;
	
	    static createFrom(source: any = {}) {
	        return new Gate3ReviewItemDTO(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.reviewer_login = source["reviewer_login"];
	        this.permission = source["permission"];
	        this.review_id = source["review_id"];
	        this.state = source["state"];
	        this.reviewed_head_sha = source["reviewed_head_sha"];
	        this.submitted_at = source["submitted_at"];
	    }
	}
	export class Gate3PreviewDTO {
	    task_run_id: string;
	    owner: string;
	    repo: string;
	    pr_number: number;
	    pr_state: string;
	    promotion_head: string;
	    main_base: string;
	    oracle_surface_digest: string;
	    required_check_digest?: string;
	    provenance_digest?: string;
	    ready: boolean;
	    issues?: string[];
	    checks?: Gate3CheckItemDTO[];
	    reviews?: Gate3ReviewItemDTO[];
	    evidence?: ImplementationEvidenceDTO[];
	    required_check_manifest_err?: string;
	    provenance_err?: string;
	
	    static createFrom(source: any = {}) {
	        return new Gate3PreviewDTO(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.task_run_id = source["task_run_id"];
	        this.owner = source["owner"];
	        this.repo = source["repo"];
	        this.pr_number = source["pr_number"];
	        this.pr_state = source["pr_state"];
	        this.promotion_head = source["promotion_head"];
	        this.main_base = source["main_base"];
	        this.oracle_surface_digest = source["oracle_surface_digest"];
	        this.required_check_digest = source["required_check_digest"];
	        this.provenance_digest = source["provenance_digest"];
	        this.ready = source["ready"];
	        this.issues = source["issues"];
	        this.checks = this.convertValues(source["checks"], Gate3CheckItemDTO);
	        this.reviews = this.convertValues(source["reviews"], Gate3ReviewItemDTO);
	        this.evidence = this.convertValues(source["evidence"], ImplementationEvidenceDTO);
	        this.required_check_manifest_err = source["required_check_manifest_err"];
	        this.provenance_err = source["provenance_err"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	export class Gate3SubmitInputDTO {
	    task_run_id: string;
	    pr_number: number;
	    owner?: string;
	    repo?: string;
	
	    static createFrom(source: any = {}) {
	        return new Gate3SubmitInputDTO(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.task_run_id = source["task_run_id"];
	        this.pr_number = source["pr_number"];
	        this.owner = source["owner"];
	        this.repo = source["repo"];
	    }
	}
	export class GateDecisionTaskDTO {
	    task_id: string;
	    title: string;
	    minimum_risk_tier: string;
	    planner_risk_tier: string;
	
	    static createFrom(source: any = {}) {
	        return new GateDecisionTaskDTO(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.task_id = source["task_id"];
	        this.title = source["title"];
	        this.minimum_risk_tier = source["minimum_risk_tier"];
	        this.planner_risk_tier = source["planner_risk_tier"];
	    }
	}
	export class GateDecisionContextDTO {
	    tasks: GateDecisionTaskDTO[];
	
	    static createFrom(source: any = {}) {
	        return new GateDecisionContextDTO(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.tasks = this.convertValues(source["tasks"], GateDecisionTaskDTO);
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	export class GateEntryDTO {
	    approval_id: string;
	    state: string;
	    gate?: string;
	    subject?: string;
	    spec_manifest_digest?: string;
	    base_commit?: string;
	    created_at?: string;
	    bindings?: gate.Binding[];
	    decision?: string;
	    reason?: string;
	    approver?: gate.Approver;
	    journal_degraded?: boolean;
	    terminal_cause?: string;
	
	    static createFrom(source: any = {}) {
	        return new GateEntryDTO(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.approval_id = source["approval_id"];
	        this.state = source["state"];
	        this.gate = source["gate"];
	        this.subject = source["subject"];
	        this.spec_manifest_digest = source["spec_manifest_digest"];
	        this.base_commit = source["base_commit"];
	        this.created_at = source["created_at"];
	        this.bindings = this.convertValues(source["bindings"], gate.Binding);
	        this.decision = source["decision"];
	        this.reason = source["reason"];
	        this.approver = this.convertValues(source["approver"], gate.Approver);
	        this.journal_degraded = source["journal_degraded"];
	        this.terminal_cause = source["terminal_cause"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	
	export class PaneLayout {
	    pins: string[];
	    focused: string;
	
	    static createFrom(source: any = {}) {
	        return new PaneLayout(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.pins = source["pins"];
	        this.focused = source["focused"];
	    }
	}
	export class SessionInfo {
	    wsid: string;
	    provider: string;
	    task_label: string;
	    resume_session_id: string;
	    created_at: string;
	    available: boolean;
	    state: string;
	    task_run_id?: string;
	    snapshot_digest?: string;
	
	    static createFrom(source: any = {}) {
	        return new SessionInfo(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.wsid = source["wsid"];
	        this.provider = source["provider"];
	        this.task_label = source["task_label"];
	        this.resume_session_id = source["resume_session_id"];
	        this.created_at = source["created_at"];
	        this.available = source["available"];
	        this.state = source["state"];
	        this.task_run_id = source["task_run_id"];
	        this.snapshot_digest = source["snapshot_digest"];
	    }
	}
	export class SpecCommitPreview {
	    token: spec.CommitToken;
	    diff: string;
	
	    static createFrom(source: any = {}) {
	        return new SpecCommitPreview(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.token = this.convertValues(source["token"], spec.CommitToken);
	        this.diff = source["diff"];
	    }
	
		convertValues(a: any, classs: any, asMap: boolean = false): any {
		    if (!a) {
		        return a;
		    }
		    if (a.slice && a.map) {
		        return (a as any[]).map(elem => this.convertValues(elem, classs));
		    } else if ("object" === typeof a) {
		        if (asMap) {
		            for (const key of Object.keys(a)) {
		                a[key] = new classs(a[key]);
		            }
		            return a;
		        }
		        return new classs(a);
		    }
		    return a;
		}
	}
	export class SpecFile {
	    content: string;
	    digest: string;
	
	    static createFrom(source: any = {}) {
	        return new SpecFile(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.content = source["content"];
	        this.digest = source["digest"];
	    }
	}
	export class TaskRunCreateSpecDTO {
	    plan_id: string;
	    task_id: string;
	    gate1_approval_id?: string;
	    gate2_approval_id?: string;
	    tca_approval_id?: string;
	    selected_risk_tier?: string;
	    permission_manifest_digest?: string;
	    expected_red_id?: string;
	    expected_red_digest?: string;
	    negative_control_id?: string;
	    negative_control_digest?: string;
	    oracle_surface_digest?: string;
	    test_commit?: string;
	    prompt?: string;
	    record_case?: string;
	
	    static createFrom(source: any = {}) {
	        return new TaskRunCreateSpecDTO(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.plan_id = source["plan_id"];
	        this.task_id = source["task_id"];
	        this.gate1_approval_id = source["gate1_approval_id"];
	        this.gate2_approval_id = source["gate2_approval_id"];
	        this.tca_approval_id = source["tca_approval_id"];
	        this.selected_risk_tier = source["selected_risk_tier"];
	        this.permission_manifest_digest = source["permission_manifest_digest"];
	        this.expected_red_id = source["expected_red_id"];
	        this.expected_red_digest = source["expected_red_digest"];
	        this.negative_control_id = source["negative_control_id"];
	        this.negative_control_digest = source["negative_control_digest"];
	        this.oracle_surface_digest = source["oracle_surface_digest"];
	        this.test_commit = source["test_commit"];
	        this.prompt = source["prompt"];
	        this.record_case = source["record_case"];
	    }
	}
	export class TaskRunStaleResultDTO {
	    task_run_id: string;
	    wsid?: string;
	    cause: string;
	    owner: string;
	    runtime_frozen: boolean;
	    gate_reconciled: boolean;
	    task_run_appended: boolean;
	
	    static createFrom(source: any = {}) {
	        return new TaskRunStaleResultDTO(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.task_run_id = source["task_run_id"];
	        this.wsid = source["wsid"];
	        this.cause = source["cause"];
	        this.owner = source["owner"];
	        this.runtime_frozen = source["runtime_frozen"];
	        this.gate_reconciled = source["gate_reconciled"];
	        this.task_run_appended = source["task_run_appended"];
	    }
	}
	export class TaskRunStartResultDTO {
	    task_run_id: string;
	    snapshot_digest: string;
	    wsid: string;
	    plan_id: string;
	    task_id: string;
	
	    static createFrom(source: any = {}) {
	        return new TaskRunStartResultDTO(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.task_run_id = source["task_run_id"];
	        this.snapshot_digest = source["snapshot_digest"];
	        this.wsid = source["wsid"];
	        this.plan_id = source["plan_id"];
	        this.task_id = source["task_id"];
	    }
	}
	export class TaskRunSummaryDTO {
	    task_run_id: string;
	    state: string;
	    plan_id: string;
	    task_id: string;
	    wsid?: string;
	    snapshot_digest: string;
	    selected_risk_tier: string;
	    permission_manifest_digest: string;
	    oracle_surface_digest: string;
	    test_commit: string;
	    implementation_base_commit: string;
	    gate1_approval_id: string;
	    gate2_approval_id: string;
	    tca_approval_id: string;
	    gate3_approval_id?: string;
	    created_at: string;
	    bound_at?: string;
	    terminal_at?: string;
	    terminal_reason?: string;
	    stale_cause?: string;
	    latched?: boolean;
	    pending_completed?: boolean;
	
	    static createFrom(source: any = {}) {
	        return new TaskRunSummaryDTO(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.task_run_id = source["task_run_id"];
	        this.state = source["state"];
	        this.plan_id = source["plan_id"];
	        this.task_id = source["task_id"];
	        this.wsid = source["wsid"];
	        this.snapshot_digest = source["snapshot_digest"];
	        this.selected_risk_tier = source["selected_risk_tier"];
	        this.permission_manifest_digest = source["permission_manifest_digest"];
	        this.oracle_surface_digest = source["oracle_surface_digest"];
	        this.test_commit = source["test_commit"];
	        this.implementation_base_commit = source["implementation_base_commit"];
	        this.gate1_approval_id = source["gate1_approval_id"];
	        this.gate2_approval_id = source["gate2_approval_id"];
	        this.tca_approval_id = source["tca_approval_id"];
	        this.gate3_approval_id = source["gate3_approval_id"];
	        this.created_at = source["created_at"];
	        this.bound_at = source["bound_at"];
	        this.terminal_at = source["terminal_at"];
	        this.terminal_reason = source["terminal_reason"];
	        this.stale_cause = source["stale_cause"];
	        this.latched = source["latched"];
	        this.pending_completed = source["pending_completed"];
	    }
	}
	export class WorkspaceConfirmationInfo {
	    required: boolean;
	    confirmed: boolean;
	    workspace: string;
	    source: string;
	    reasons: string[];
	
	    static createFrom(source: any = {}) {
	        return new WorkspaceConfirmationInfo(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.required = source["required"];
	        this.confirmed = source["confirmed"];
	        this.workspace = source["workspace"];
	        this.source = source["source"];
	        this.reasons = source["reasons"];
	    }
	}

}

export namespace plan {
	
	export class Command {
	    executable: string;
	    argv: string[];
	
	    static createFrom(source: any = {}) {
	        return new Command(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.executable = source["executable"];
	        this.argv = source["argv"];
	    }
	}
	export class ExpectedFailure {
	    test_ids: string[];
	    matcher: string;
	
	    static createFrom(source: any = {}) {
	        return new ExpectedFailure(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.test_ids = source["test_ids"];
	        this.matcher = source["matcher"];
	    }
	}

}

export namespace spec {
	
	export class CommitToken {
	    HeadOID: string;
	    TreeDigest: string;
	    AnalysisBase: string;
	
	    static createFrom(source: any = {}) {
	        return new CommitToken(source);
	    }
	
	    constructor(source: any = {}) {
	        if ('string' === typeof source) source = JSON.parse(source);
	        this.HeadOID = source["HeadOID"];
	        this.TreeDigest = source["TreeDigest"];
	        this.AnalysisBase = source["AnalysisBase"];
	    }
	}

}

