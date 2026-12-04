// beamsig content script: find beam signatures on GitHub pages, verify them
// locally against a pinned Teleport CA, and render the result.
//
// GitHub itself cannot verify these commits — it matches SSH signatures only
// against keys a user registered and has no notion of an SSH certificate
// authority, so the native badge reads "Unverified" with reason `unknown_signature_type`.
// We leave GitHub's badge alone and add our own panel next to it, because
// overwriting it would misrepresent what GitHub checked.
(function () {
  "use strict";

  const ns = globalThis.Beamsig;
  const { github, ui, verify } = ns;

  const PANEL_ID = "beamsig-panel";

  let lastKey = null;
  let pending = null;

  const log = (...a) => console.debug("[beamsig]", ...a);

  // ---- trust anchors --------------------------------------------------------

  // The user's extra CAs, then CAs discovered earlier and
  // pinned on first use (see lib/discover.js). Order does not matter for
  // verification; it is only the set that counts.
  let casPromise = null;

  async function storedDiscoveredPins() {
    const all = await chrome.storage.local.get(null);
    return Object.entries(all)
      .filter(([k]) => k.startsWith(ns.discover.PIN_PREFIX))
      .flatMap(([k, v]) =>
        ns.discover.parseExport(v.text, k.slice(ns.discover.PIN_PREFIX.length))
      );
  }

  function loadCAs(settings) {
    if (!casPromise) {
      casPromise = storedDiscoveredPins()
        .then((pins) => verify.loadPinnedCAs([...(settings.extraCAs || []), ...pins]))
        .catch((e) => {
          casPromise = null;
          throw e;
        });
    }
    return casPromise;
  }

  // ---- discovery ------------------------------------------------------------

  // Fenced (allowlist, TOFU pin): see lib/discover.js, and beamsig/discover.py which it
  // mirrors. Only reached when no known CA matched AND the certificate names a
  // cluster on the user's allowlist.
  class DiscoveryRefused extends Error {}

  const discovering = new Map(); // cluster -> Promise<CAs>, so concurrent checks share one fetch

  function askBackground(cluster) {
    return new Promise((resolve, reject) => {
      chrome.runtime.sendMessage({ type: "beamsig:fetch-ca", cluster }, (res) => {
        if (chrome.runtime.lastError) return reject(new Error(chrome.runtime.lastError.message));
        if (!res || !res.ok) return reject(new Error((res && res.error) || "no answer"));
        resolve(res.text);
      });
    });
  }

  function discoverCluster(cluster, settings) {
    const patterns = ns.discover.effectiveAllow(settings.discoverAllow);
    if (!patterns.length) {
      throw new DiscoveryRefused("discovery is turned off in the extension options");
    }
    if (!ns.discover.allowed(cluster, patterns)) {
      throw new DiscoveryRefused(
        `cluster ${cluster} is not covered by the discovery allowlist [${patterns.join(", ")}]`
      );
    }
    if (!discovering.has(cluster)) {
      const key = ns.discover.PIN_PREFIX + cluster;
      const p = (async () => {
        const existing = (await chrome.storage.local.get(key))[key];
        if (existing) {
          // Pinned by another tab after this one loaded its CAs. Use that pin
          // (never fetch over it), and reload the known set to include it.
          casPromise = null;
          return verify.loadPinnedCAs(ns.discover.parseExport(existing.text, cluster));
        }
        const text = await askBackground(cluster);
        const entries = ns.discover.parseExport(text, cluster);
        if (!entries.length) throw new Error(`no CA found in ${cluster}'s export`);
        const cas = await verify.loadPinnedCAs(entries);
        try {
          await chrome.storage.local.set({ [key]: { text, fetchedAt: Date.now() } });
        } catch (e) { /* not fatal: it will be rediscovered next time */ }
        casPromise = null; // so the new pin is part of the known set from now on
        return cas;
      })();
      // Failures are not remembered (a transient network error must not stick);
      // a success is, so concurrent checks for one tenant share the result.
      p.catch(() => discovering.delete(cluster));
      discovering.set(cluster, p);
    }
    return discovering.get(cluster);
  }

  // ---- verification ---------------------------------------------------------

  // Returns {state, att?, message?} where state is one of:
  //   "verified"  a beam signature that passed every check
  //   "notbeam"   a valid signature that simply is not a beam signature
  //   "untrusted" signed by a CA we do not hold (cli.py: UNTRUSTED CLUSTER)
  //   "failed"    beam-shaped but a check failed — this one matters
  //   "nosig" | "notsshsig" | "error"
  async function verifyCommit(owner, repo, sha, settings) {
    const record = await github.fetchCommitVerification(owner, repo, sha, settings);
    if (!record.signature) {
      return { state: "nosig", record };
    }
    if (!github.looksLikeSSHSig(record.signature)) {
      return {
        state: "notsshsig",
        record,
        message:
          "This commit is signed, but not with an SSH signature " +
          `(GitHub reports reason "${record.githubReason}"). beamsig only ` +
          "verifies SSHSIG signatures made with a Teleport beam certificate.",
      };
    }

    const cas = await loadCAs(settings);
    const payloadBytes = ns.wire.TE.encode(record.payload || "");
    const ct = github.committerTime(record.payload || "");
    const attempt = (list) =>
      verify.verifySSHSig(record.signature, payloadBytes, list, {
        namespace: "git",
        claimedTime: ct ? ct.timestamp : undefined,
      });

    const classify = (e) => {
      const msg = e.message || String(e);
      // Distinguish "this is somebody else's signature, which is fine" from
      // "this looks like a beam signature and something is wrong".
      const state = e.code === "untrusted-ca" ? "untrusted" : verify.NOT_BEAM_CODES.has(e.code) ? "notbeam" : "failed";
      return { state, message: msg, record };
    };

    try {
      return { state: "verified", att: await attempt(cas), record };
    } catch (e) {
      // Only an unknown CA can be helped by discovery, and the cluster named
      // by the certificate is merely where to ask: the unauthenticated claim.
      // Hostnames ignore case and may end in a dot: EXAMPLE.beams.run is example.beams.run.
      const cluster = e.code === "untrusted-ca" ? verify.normCluster(e.clusterHint) : "";
      if (!cluster) return classify(e);
      // A CA we already hold for the cluster it claims did not sign it. That
      // is a false claim (or a rotation to confirm by hand), not "somebody
      // else's signature", and never a reason to fetch a replacement.
      const falseClaim = (known) => ({
        state: "failed",
        message:
          `certificate claims cluster ${cluster} but is not signed by the CA ` +
          `${known.discovered ? "pinned on first use" : "configured"} for it ` +
          `(${known.fingerprint}). If the cluster rotated its CA, confirm the new ` +
          "fingerprint with the cluster's operator, then add the new CA from " +
          `https://${cluster}/webapi/auth/export?type=user to the Additional CAs box in the ` +
          "extension options. Keep the old one: it still verifies older commits",
        record,
      });
      const known = cas.find((c) => verify.normCluster(c.cluster) === cluster);
      if (known) return falseClaim(known);

      let found;
      try {
        found = await discoverCluster(cluster, settings);
      } catch (de) {
        log("discovery not done", cluster, de.message);
        const r = classify(e);
        r.message += ` (discovery not attempted: ${de.message})`;
        if (!(de instanceof DiscoveryRefused)) r.message = r.message.replace("not attempted", "failed");
        return r;
      }
      try {
        return { state: "verified", att: await attempt(found), record };
      } catch (e2) {
        // The cluster's CA (now pinned, here or by another tab) did not sign
        // it: the same false claim as above, so the same message.
        if (e2.code === "untrusted-ca") return falseClaim(found[0]);
        return classify(e2);
      }
    }
  }

  // ---- anchoring ------------------------------------------------------------

  // GitHub's DOM is not a contract, so this is a cascade that always ends up
  // somewhere visible. Verified against github.com in Chrome 152 (Oct 2026) by
  // comparing the chosen anchor with the live DOM.
  //
  // GitHub currently renders the commit header with Primer React and CSS
  // modules, so class names carry a per-build hash suffix:
  //
  //   button.SignedCommitBadge-module__clickableLabel__seodh   <- "Unverified"
  //   div.ml-2
  //   div.CommitAttribution-module__CommitAttributionContainer__I_rfs
  //   div.d-flex.flex-column.gap-2.width-full
  //   div.prc-PageHeader-Description-w-ejP
  //   div.prc-PageHeader-PageHeader-YLwBQ
  //
  // The module *prefix* survives rebuilds; only the hash changes. So we match on
  // the prefix with [class*=…] and never on a full class name. The panel is
  // ~800px tall and must not be dropped into the inline flex row that holds the
  // attribution text, so it goes after that row.
  function findAnchor() {
    const badge = document.querySelector('[class*="SignedCommitBadge-module"]');
    if (badge) {
      // Become the next sibling of the attribution row, inside the header's
      // gap-spaced column.
      const attribution = badge.closest('[class*="CommitAttribution-module"]');
      if (attribution) {
        return { node: attribution, how: "badge→CommitAttribution" };
      }

      const desc = badge.closest('[class*="PageHeader-Description"]');
      if (desc) return { node: desc, how: "badge→PageHeader-Description" };
    }
    return null;
  }

  function mount(node) {
    document.getElementById(PANEL_ID)?.remove();
    node.id = PANEL_ID;
    const anchor = findAnchor();
    if (anchor) {
      log("anchored via", anchor.how);
      anchor.node.insertAdjacentElement("afterend", node);
    } else {
      log("no anchor found; using the floating panel");
      node.classList.add("beamsig-floating");
      document.body.appendChild(node);
    }
  }

  // ---- single commit page ---------------------------------------------------

  // The user may navigate while a verification is in flight; a late result must
  // not paint a panel for a commit they are no longer looking at.
  const isStale = (key) => key !== lastKey;

  async function runCommitPage(ctx, key) {
    const settings = await github.getSettings();
    let result;
    try {
      result = await verifyCommit(ctx.owner, ctx.repo, ctx.sha, settings);
    } catch (e) {
      if (isStale(key)) return;
      const rateLimited = e instanceof github.RateLimited;
      mount(
        ui.failPanel(
          rateLimited ? "Could not check for a beam signature" : "beamsig error",
          e.message,
          null,
          "info"
        )
      );
      return;
    }

    if (isStale(key)) return;
    const fromCache = { fromCache: !!(result.record && result.record.fromCache) };

    switch (result.state) {
      case "verified":
        mount(ui.panel(result.att, fromCache));
        break;
      case "failed":
        mount(
          ui.failPanel(
            "Beam signature did NOT verify",
            result.message,
            fromCache,
            "bad"
          )
        );
        break;
      case "untrusted":
        mount(
          ui.failPanel(
            "Untrusted cluster",
            `${result.message}. To trust this cluster, add its CA to the Additional CAs box in the extension options.`,
            fromCache,
            "info"
          )
        );
        break;
      case "notbeam":
        mount(
          ui.failPanel("Not a beam signature", result.message, fromCache, "info")
        );
        break;
      case "notsshsig":
        mount(
          ui.failPanel("Not an SSH signature", result.message, fromCache, "info")
        );
        break;
      case "nosig":
      default:
        // Nothing to say about an unsigned commit; stay out of the way.
        break;
    }
  }

  // ---- dispatch and SPA navigation -----------------------------------------

  function run() {
    const commit = github.parseCommitUrl(location.href);
    if (!commit) {
      document.getElementById(PANEL_ID)?.remove();
      lastKey = null;
      return;
    }

    const key = `${commit.owner}/${commit.repo}@${commit.sha}`;
    if (key === lastKey) return;
    // A different page: the previous commit's panel must not linger on it,
    // whatever this one turns out to need (an unsigned commit draws nothing).
    document.getElementById(PANEL_ID)?.remove();
    lastKey = key;
    // The README's sign that the extension ran, so it must log even when no panel follows.
    log("checking commit", key);

    runCommitPage(commit, key).catch((e) => log("unexpected failure", e));
  }

  function schedule() {
    clearTimeout(pending);
    pending = setTimeout(run, 150);
  }

  // GitHub navigates with Turbo and streams content in, so watch all of it.
  for (const ev of ["turbo:load", "turbo:render", "popstate"]) {
    window.addEventListener(ev, schedule);
  }

  let lastHref = location.href;
  new MutationObserver(() => {
    if (location.href !== lastHref) {
      lastHref = location.href;
      schedule();
    }
  }).observe(document.documentElement, { childList: true, subtree: true });

  schedule();
})();
