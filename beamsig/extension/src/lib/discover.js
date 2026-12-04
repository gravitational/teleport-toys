// CA discovery for an unseen Beams tenant (*.beams.run and *.beams.sh): fetch
// https://<cluster>/webapi/auth/export?type=user over verified HTTPS and pin
// the first CA it returns. JS twin of beamsig/beamsig/discover.py, whose
// docstring carries the full argument. A discovered CA vouches only for its own
// cluster and is always reported as discovered, never as operator-pinned.
(function (root) {
  "use strict";

  const ns = (root.Beamsig = root.Beamsig || {});

  // Every Beams tenant, production and staging. Mirrors DEFAULT_ALLOW in
  // discover.py.
  const DEFAULT_ALLOW = ["*.beams.run", "*.beams.sh"];

  // The allowlist in force. `stored` is what the options page saved: [] when
  // discovery is off. Anything else, including a custom list an older build
  // saved, is the default.
  function effectiveAllow(stored) {
    return Array.isArray(stored) && !stored.length ? [] : DEFAULT_ALLOW;
  }
  const PIN_PREFIX = "pin:";
  const MAX_EXPORT_BYTES = 20000;
  const MAX_CA_LINES = 10;

  // A bare, lowercase DNS hostname: no scheme, port, path, userinfo or IP
  // literal. Stricter than the Python CLUSTER_RE because anything else would be
  // a surprising thing to hand to fetch().
  const HOSTNAME_RE =
    /^(?=.{1,253}$)(?:[a-z0-9](?:[a-z0-9-]{0,61}[a-z0-9])?\.)+[a-z][a-z0-9-]{0,61}[a-z0-9]$/;

  // fnmatch semantics, as in discover.py: `*` any run, `?` one character.
  function globToRegExp(glob) {
    const esc = String(glob)
      .trim()
      .toLowerCase()
      .replace(/[.+^${}()|[\]\\]/g, "\\$&")
      .replace(/\*/g, ".*")
      .replace(/\?/g, ".");
    return new RegExp(`^${esc}$`);
  }

  function allowed(cluster, patterns) {
    if (typeof cluster !== "string" || !HOSTNAME_RE.test(cluster) || cluster.includes("..")) {
      return false;
    }
    return (patterns || []).some((p) => String(p).trim() && globToRegExp(p).test(cluster));
  }

  function exportUrl(cluster) {
    return `https://${cluster}/webapi/auth/export?type=user`;
  }

  // Turn a `/webapi/auth/export?type=user` body into entries that
  // verify.loadPinnedCAs understands. One `cert-authority <type> <key>
  // clustername=<name>&type=user` line per active CA (more than one during a
  // rotation). A line naming a DIFFERENT cluster than the one we asked is
  // dropped rather than trusted.
  function parseExport(text, cluster) {
    const out = [];
    for (const raw of String(text).split("\n")) {
      const line = raw.trim();
      if (!line || line.startsWith("#")) continue;
      if (!/\bAAAA\S+/.test(line)) continue;
      const m = /clustername=([^&\s]+)/.exec(line);
      if (m && m[1] !== cluster) continue;
      out.push({ cluster, line, discovered: true });
      if (out.length >= MAX_CA_LINES) break;
    }
    return out;
  }

  ns.discover = {
    DEFAULT_ALLOW,
    effectiveAllow,
    PIN_PREFIX,
    MAX_EXPORT_BYTES,
    allowed,
    exportUrl,
    parseExport,
  };
})(typeof globalThis !== "undefined" ? globalThis : self);
