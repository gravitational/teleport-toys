// Approval gate. plan-runner never trusts a CR handed to it on the command line;
// it loads the CR from the Access Request itself, via the native identity, and
// re-checks the request state on every tool call (with a short cache).

import { readFileSync } from "node:fs";
import { parseCR, validateCommands, validateChangeSemantics, type CR } from "../shared/cr";
import { nativeEnv } from "../shared/native";
import { getRequest, runJson, runOk, type AccessRequest, type TshStatus } from "../shared/teleport";

export interface ApprovalConfig {
  requestId: string;
  crFile: string;
  proxy: string;
  /** Exact role the request must name. */
  approvalRole: string;
  allowedExecutables: readonly string[];
  /** cache TTL for the request lookup */
  cacheMs?: number;
}

export interface Approval {
  request: AccessRequest;
  cr: CR;
}

export interface ApprovalStatus {
  request: AccessRequest;
  cr: CR;
  approved: boolean;
  reason?: string;
}

export class ApprovalGate {
  private cached?: { at: number; value: ApprovalStatus };
  private readonly deployedPlan: CR;
  private readonly executorUsername: string;

  constructor(private readonly config: ApprovalConfig) {
    this.deployedPlan = parseCR(readFileSync(config.crFile, "utf8"));
    if (!this.deployedPlan.executor) throw new Error("native executor requires a bound plan");
    this.executorUsername = this.deployedPlan.executor.username;
  }

  /**
   * Load the request and its CR (the CR is readable while PENDING; the reason is
   * immutable). `approved` is true only when state is APPROVED, unexpired, and
   * the request names the approval role.
   */
  async status(): Promise<ApprovalStatus> {
    const ttl = this.config.cacheMs ?? 10_000;
    if (this.cached && Date.now() - this.cached.at < ttl) return this.cached.value;

    const request = await getRequest(this.config.requestId, {
      proxy: this.config.proxy,
      env: nativeEnv(),
      myRequests: true,
    });
    if (!request) {
      throw new Error(`access request ${this.config.requestId} not found (or not visible to the executor)`);
    }

    const submittedPlan = parseCR(request.reason);
    validateCommands(submittedPlan, this.config.allowedExecutables);
    validateChangeSemantics(submittedPlan);
    const reason = this.rejectionReason(request, submittedPlan);
    const value: ApprovalStatus = { request, cr: this.deployedPlan, approved: !reason, reason };
    this.cached = { at: Date.now(), value };
    return value;
  }

  private rejectionReason(request: AccessRequest, submittedPlan: CR): string | undefined {
    if (JSON.stringify(submittedPlan) !== JSON.stringify(this.deployedPlan)) {
      return "request differs from the immutable deployed plan";
    }
    if (request.user !== this.executorUsername) return "request belongs to another identity";
    if (request.state !== "APPROVED") return `access request is ${request.state}, not APPROVED`;
    if (request.roles.length !== 1 || request.roles[0] !== this.config.approvalRole) {
      return `access request does not request role ${this.config.approvalRole}`;
    }

    const expiry = request.accessExpiry ?? request.expires;
    const expiresAt = Date.parse(expiry);
    if (!expiry || !Number.isFinite(expiresAt) || expiresAt <= Date.now()) {
      return `access request expired at ${expiry}`;
    }
    return undefined;
  }

  /** Throws if the request is not currently approved and valid. */
  async require(): Promise<Approval> {
    this.invalidate();
    const approval = await this.status();
    if (!approval.approved) throw new Error(approval.reason);
    // Reuse an active grant. The native signer owns reissuance; an extra login
    // is unnecessary and may switch certificates while a command is running.
    const status = await runJson<TshStatus>(
      ["tsh", "--proxy", this.config.proxy, "status", "--format=json"],
      { env: nativeEnv(), echo: false },
    );
    if (!status.active?.active_requests?.includes(approval.request.id)) {
      await runOk(
        ["tsh", "--proxy", this.config.proxy, "login", `--request-id=${approval.request.id}`],
        { env: nativeEnv(), timeoutMs: 30_000, echo: false },
      );
    }
    return { request: approval.request, cr: approval.cr };
  }

  invalidate(): void {
    this.cached = undefined;
  }
}

/** Local development only: CR from a file, always "approved" for user `dev`. */
export class DevApprovalGate {
  private readonly value: Approval;
  constructor(file: string, allowedExecutables: readonly string[]) {
    const cr = parseCR(readFileSync(file, "utf8"));
    validateCommands(cr, allowedExecutables);
    this.value = {
      cr,
      request: { id: "dev", user: "dev", roles: [], state: "APPROVED", reason: "", created: "", expires: "" },
    };
  }
  async require(): Promise<Approval> {
    return this.value;
  }
  async status(): Promise<ApprovalStatus> {
    return { ...this.value, approved: true };
  }
  invalidate(): void {}
}
