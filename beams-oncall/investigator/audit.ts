/** Build a cluster-scoped Teleport audit query, including resource subresources. */
export function auditQuery(cluster: string, since: string, options: {
  namespace?: string; resourceKind?: string; resourceName?: string; includeReads?: boolean; limit: number;
}): string {
  const literal = (value: string) => `'${value.replace(/'/g, "''")}'`;
  const clauses = [`time >= ${literal(since)}`];
  if (!options.includeReads) clauses.push("verb IN ('PATCH','PUT','POST','DELETE')");
  clauses.push(`kubernetes_cluster = ${literal(cluster)}`);
  if (options.namespace) clauses.push(`resource_namespace = ${literal(options.namespace)}`);
  if (options.resourceKind) {
    // API audit kinds include subresources, for example deployments/scale.
    if (!/^[a-z0-9][a-z0-9./-]*$/.test(options.resourceKind)) throw new Error("invalid Kubernetes resource kind for audit lookup");
    clauses.push(`(resource_kind = ${literal(options.resourceKind)} OR resource_kind LIKE ${literal(options.resourceKind + "/%")})`);
  }
  if (options.resourceName) clauses.push(`resource_name = ${literal(options.resourceName)}`);
  return `SELECT time, user, verb, resource_kind, resource_namespace, resource_name, response_code FROM kube_request WHERE ${clauses.join(" AND ")} ORDER BY time DESC LIMIT ${options.limit}`;
}
