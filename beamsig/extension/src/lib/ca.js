// Pinned Teleport SSH user CA(s) shipped with the extension.
//
// None are shipped. A verified result says "beam <uuid> of cluster <host>",
// and the cluster is part of that identity rather than a trust decision, so
// CAs for Beams tenants are discovered on first use instead (see
// lib/discover.js). Users can pin further CAs in the options page.
//
// If you build your own copy for one cluster, pin it here BY VALUE, with its
// fingerprint. Do not make this fetch from the cluster at render time: that
// trusts the network instead of the pin, and /webapi/auth/export is not
// CORS-accessible from github.com anyway.
//
// Source: GET https://<cluster>/webapi/auth/export?type=user
// Note the export format is NOT valid OpenSSH allowed_signers (it has no
// leading principal field) — see REPORT.md §6.5. We only need the base64 blob,
// so we parse it with sshcert.parseLine, which picks out the AAAA... token.
//
// Each entry: { cluster, fingerprint, line }, where line is in Teleport
// export / authorized_keys / allowed_signers shape. The cluster name labels
// the pin; the fingerprint is cross-checked at verify time as a tripwire
// against someone editing the blob without updating it.
(function (root) {
  "use strict";

  const ns = (root.Beamsig = root.Beamsig || {});

  const PINNED_CAS = [];

  ns.ca = { PINNED_CAS };
})(typeof globalThis !== "undefined" ? globalThis : self);
