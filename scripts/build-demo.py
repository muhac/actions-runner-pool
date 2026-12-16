#!/usr/bin/env python3
"""Prepare the dashboard template and CSS for GitHub Pages.

Run python3 scripts/build-demo.py [output_dir] (default ./site).

The dashboard is a Go template. This script evaluates its if/else/end
actions itself, with the values in TEMPLATE_DATA, and stops on any
action it does not know, so a template change cannot ship a page with
raw template syntax in it. It then checks every inline script with
`node --check`; in CI a missing node is an error.
"""

from __future__ import annotations

import os
import re
import shutil
import subprocess
import sys
import tempfile
from pathlib import Path

REPO = Path(__file__).resolve().parent.parent
SRC = REPO / "internal/httpapi/handlers/templates/dashboard.html"
CSS = REPO / "internal/httpapi/handlers/templates/css/pico.green.min.css"
OUT_ROOT = Path(sys.argv[1]) if len(sys.argv) > 1 else REPO / "site"
OUT_DIR = OUT_ROOT / "demo"

# What the server renders once admin writes are enabled. The mock below
# answers retry, cancel and rotation, so the demo shows those controls.
TEMPLATE_DATA = {"AllowAdminEdit": True, "AdminTokenMissing": False}

ACTION = re.compile(r"\{\{(-?)\s*(.*?)\s*(-?)\}\}", re.S)
CONDITION = re.compile(r"if (not )?\.(\w+)")
INLINE_SCRIPT = re.compile(r"<script>(.*?)</script>", re.S)

BANNER = """\
<aside style="background:#fff8c5;border-bottom:1px solid #d4a72c;padding:0.5rem 1rem;text-align:center;font-size:0.85rem;color:#6b4d00;">
  🪉 Live demo — UI only, mock data, no backend.
  <a href="https://github.com/muhac/actions-runner-pool" style="color:inherit;text-decoration:underline;">View source on GitHub</a>
</aside>
"""

# Install the mock before the dashboard's first API request.
SHIM = r"""<script>
(() => {
  const NOW = Date.now();
  const minutesAgo = (n) => new Date(NOW - n * 60_000).toISOString();
  // Mock data: low, round numbers so readers don't mistake the demo
  // for a snapshot of a real deployment. Repos are pinned to public
  // ones the maintainer doesn't mind appearing in screenshots.
  const STATE = {
    jobs: [
      { id: 101, repo: "muhac/muhac", job_name: "update-readme",
        workflow_name: "Profile", labels: "self-hosted",
        run_id: 100, run_attempt: 1, runner_id: 0, runner_name: "",
        status: "pending", conclusion: "", updated_at: minutesAgo(0.5) },
      { id: 102, repo: "muhac/muhac", job_name: "deploy-pages",
        workflow_name: "Profile", labels: "self-hosted",
        run_id: 100, run_attempt: 1, runner_id: 0, runner_name: "",
        status: "dispatched", conclusion: "", updated_at: minutesAgo(1) },
      { id: 103, repo: "muhac/actions-runner-pool", job_name: "test",
        workflow_name: "CI", labels: "self-hosted",
        run_id: 99, run_attempt: 1,
        runner_id: 401, runner_name: "gharp-99-a1b2c3d4",
        status: "in_progress", conclusion: "", updated_at: minutesAgo(2) },
      { id: 104, repo: "muhac/actions-runner-pool", job_name: "smoke",
        workflow_name: "CI", labels: "self-hosted",
        run_id: 99, run_attempt: 1,
        runner_id: 402, runner_name: "gharp-99-d4e5f6a7",
        status: "in_progress", conclusion: "", updated_at: minutesAgo(3) },
      { id: 105, repo: "muhac/actions-runner-pool", job_name: "integration",
        workflow_name: "CI", labels: "self-hosted",
        run_id: 99, run_attempt: 1,
        runner_id: 403, runner_name: "gharp-99-789abc12",
        status: "in_progress", conclusion: "", updated_at: minutesAgo(4) },
      { id: 110, repo: "muhac/actions-runner-pool", job_name: "test",
        workflow_name: "CI", labels: "self-hosted",
        run_id: 98, run_attempt: 1,
        runner_id: 391, runner_name: "gharp-98-x1y2z3w4",
        status: "completed", conclusion: "success", updated_at: minutesAgo(15) },
      { id: 111, repo: "muhac/muhac", job_name: "deploy-pages",
        workflow_name: "Profile", labels: "self-hosted",
        run_id: 95, run_attempt: 1,
        runner_id: 388, runner_name: "gharp-95-4q5w6e7r",
        status: "completed", conclusion: "failure", updated_at: minutesAgo(22) },
      { id: 112, repo: "muhac/actions-runner-pool", job_name: "publish",
        workflow_name: "Release", labels: "self-hosted",
        run_id: 93, run_attempt: 2,
        runner_id: 379, runner_name: "gharp-93-r7t8y9u0",
        status: "completed", conclusion: "cancelled", updated_at: minutesAgo(40) },
      { id: 113, repo: "muhac/actions-runner-pool", job_name: "lint",
        workflow_name: "CI", labels: "self-hosted",
        run_id: 92, run_attempt: 1,
        runner_id: 374, runner_name: "gharp-92-u1i2o3p4",
        status: "completed", conclusion: "success", updated_at: minutesAgo(60) },
      { id: 114, repo: "muhac/muhac", job_name: "update-readme",
        workflow_name: "Profile", labels: "self-hosted",
        run_id: 91, run_attempt: 1,
        runner_id: 366, runner_name: "gharp-91-a9b8c7d6",
        status: "completed", conclusion: "success", updated_at: minutesAgo(90) },
    ],
    capacity: { max_concurrent_runners: 4 },
    nextId: 200,
  };

  const buildStats = () => {
    const byStatus = { pending: 0, dispatched: 0, in_progress: 0, completed: 0 };
    let active = 0;
    for (const j of STATE.jobs) {
      byStatus[j.status] = (byStatus[j.status] || 0) + 1;
      if (j.status === "dispatched" || j.status === "in_progress") active++;
    }
    return {
      jobs: byStatus,
      capacity: {
        active_runners: active,
        available_slots: Math.max(0, STATE.capacity.max_concurrent_runners - active),
        max_concurrent_runners: STATE.capacity.max_concurrent_runners,
      },
    };
  };

  const filterJobs = (params) => {
    const wantStatuses = params.getAll("status");
    const repo = (params.get("repo") || "").trim();
    const limit = parseInt(params.get("limit") || "50", 10);
    let out = STATE.jobs.slice();
    if (wantStatuses.length > 0) out = out.filter(j => wantStatuses.includes(j.status));
    if (repo) out = out.filter(j => j.repo === repo);
    out.sort((a, b) => b.updated_at.localeCompare(a.updated_at));
    return { jobs: out.slice(0, limit) };
  };

  const cancelJob = (id) => {
    const j = STATE.jobs.find(j => j.id === id);
    if (!j) return false;
    if (j.status !== "pending" && j.status !== "dispatched") return false;
    j.status = "completed";
    j.conclusion = "cancelled";
    j.updated_at = new Date().toISOString();
    return true;
  };

  const retryJob = (id) => {
    const orig = STATE.jobs.find(j => j.id === id);
    if (!orig || orig.status !== "completed") return false;
    STATE.jobs.unshift({
      ...orig,
      id: STATE.nextId++,
      run_attempt: orig.run_attempt + 1,
      status: "pending",
      conclusion: "",
      runner_id: 0,
      runner_name: "",
      updated_at: new Date().toISOString(),
    });
    return true;
  };

  const json = (obj, status = 200) => Promise.resolve(new Response(
    JSON.stringify(obj),
    { status, headers: { "Content-Type": "application/json" } }
  ));
  const text = (body, status = 200) => Promise.resolve(new Response(
    body, { status, headers: { "Content-Type": "text/plain" } }
  ));

  const realFetch = window.fetch.bind(window);
  window.fetch = function (input, init) {
    const url = typeof input === "string" ? input : input.url;
    const u = new URL(url, location.href);
    const method = (init?.method || "GET").toUpperCase();

    if (u.pathname === "/stats" && method === "GET") return json(buildStats());
    if (u.pathname === "/jobs" && method === "GET") return json(filterJobs(u.searchParams));

    if (u.pathname === "/admin/app-config" && method === "PATCH") {
      const field = Object.keys(JSON.parse(init.body))[0];
      return json({ rotated: [field], [field + "_fingerprint"]: "sha256:demo00000000" });
    }

    const action = u.pathname.match(/^\/jobs\/(\d+)\/(retry|cancel)$/);
    if (action && method === "POST") {
      const id = parseInt(action[1], 10);
      const ok = action[2] === "retry" ? retryJob(id) : cancelJob(id);
      return ok
        ? json({ ok: true })
        : text("not actionable in current state", 409);
    }

    // Anything else (e.g. CSS, favicon) goes through the real fetch.
    return realFetch(input, init);
  };

  // The token affordance is meaningless on a no-auth demo — hide it
  // rather than have it open a useless dialog.
  document.addEventListener("DOMContentLoaded", () => {
    const t = document.getElementById("tokenButton");
    if (t) t.style.display = "none";
  });
})();
</script>
"""


def render(src: str) -> str:
    """Evaluate the template's conditionals the way html/template would."""

    def fail(m: re.Match[str], why: str) -> None:
        line = src.count("\n", 0, m.start()) + 1
        sys.exit(f"build-demo: {SRC.name}:{line}: {why}: {m.group(0)}")

    out: list[str] = []
    # One entry per open {{if}}: [emitting outside it, its condition, else seen].
    stack: list[list[bool]] = []
    emitting = True
    trim_left = False
    pos = 0
    for m in ACTION.finditer(src):
        text = src[pos : m.start()]
        if trim_left:
            text = text.lstrip()
        if m.group(1):
            text = text.rstrip()
        if emitting:
            out.append(text)
        trim_left = bool(m.group(3))
        pos = m.end()

        action = m.group(2)
        cond = CONDITION.fullmatch(action)
        if cond:
            if cond.group(2) not in TEMPLATE_DATA:
                fail(m, "no value in TEMPLATE_DATA for this field")
            value = TEMPLATE_DATA[cond.group(2)] != bool(cond.group(1))
            stack.append([emitting, value, False])
            emitting = emitting and value
        elif action == "else":
            if not stack or stack[-1][2]:
                fail(m, "else without a matching if")
            stack[-1][2] = True
            emitting = stack[-1][0] and not stack[-1][1]
        elif action == "end":
            if not stack:
                fail(m, "end without a matching if")
            emitting = stack.pop()[0]
        else:
            fail(m, "template action this script cannot evaluate")

    if stack:
        sys.exit(f"build-demo: {SRC.name}: {len(stack)} unclosed if")
    tail = src[pos:]
    out.append(tail.lstrip() if trim_left else tail)
    html = "".join(out)
    if "{{" in html:
        line = html.count("\n", 0, html.index("{{")) + 1
        sys.exit(f"build-demo: template syntax left in the output at line {line}")
    return html


def check_scripts(html: str) -> None:
    """Fail on a script the browser would refuse to run."""
    node = shutil.which("node")
    if node is None:
        if os.environ.get("CI"):
            sys.exit("build-demo: node is required in CI to check the page scripts")
        print("build-demo: node not found, page scripts NOT syntax-checked")
        return
    scripts = INLINE_SCRIPT.findall(html)
    if len(scripts) != 2:
        sys.exit(f"build-demo: expected the mock and the dashboard script, found {len(scripts)}")
    with tempfile.TemporaryDirectory() as tmp:
        for i, body in enumerate(scripts):
            path = Path(tmp) / f"inline-{i}.cjs"
            path.write_text(body)
            res = subprocess.run([node, "--check", str(path)], capture_output=True, text=True)
            if res.returncode != 0:
                sys.exit(f"build-demo: inline script {i} does not parse:\n{res.stderr}")
    print(f"checked {len(scripts)} inline scripts with node --check")


def patch(html: str) -> str:
    """Require each insertion point to occur exactly once."""
    css_anchor = 'href="/css/pico.green.min.css"'
    body_anchor = "<body>"
    script_anchor = "  <script>"

    if html.count(css_anchor) != 1:
        sys.exit(
            f"build-demo: expected exactly 1 CSS anchor "
            f"({css_anchor!r}), found {html.count(css_anchor)}"
        )
    if html.count(body_anchor) != 1:
        sys.exit(
            f"build-demo: expected exactly 1 body open tag, "
            f"found {html.count(body_anchor)}"
        )
    if html.count(script_anchor) != 1:
        sys.exit(
            f"build-demo: expected exactly 1 leading-2-space "
            f"<script> anchor, found {html.count(script_anchor)}"
        )

    html = html.replace(css_anchor, 'href="css/pico.green.min.css"', 1)
    html = html.replace(body_anchor, body_anchor + "\n" + BANNER, 1)
    html = html.replace(script_anchor, SHIM + script_anchor, 1)
    return html


def main() -> None:
    if not SRC.exists():
        sys.exit(f"build-demo: source not found at {SRC}")
    if not CSS.exists():
        sys.exit(f"build-demo: pico CSS not found at {CSS}")

    OUT_DIR.mkdir(parents=True, exist_ok=True)
    (OUT_DIR / "css").mkdir(exist_ok=True)
    shutil.copy(CSS, OUT_DIR / "css/pico.green.min.css")

    out_html = patch(render(SRC.read_text()))
    check_scripts(out_html)
    (OUT_DIR / "index.html").write_text(out_html)

    print(f"wrote {OUT_DIR / 'index.html'} ({len(out_html):,} bytes)")
    print(f"wrote {OUT_DIR / 'css/pico.green.min.css'}")


if __name__ == "__main__":
    main()
