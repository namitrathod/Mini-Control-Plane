const $ = (id) => document.getElementById(id);

let generatedSpec = null;

async function api(path, opts = {}) {
  const res = await fetch(path, {
    headers: { "Content-Type": "application/json", ...(opts.headers || {}) },
    ...opts,
  });
  const text = await res.text();
  let body = null;
  try { body = text ? JSON.parse(text) : null; } catch { body = { raw: text }; }
  if (!res.ok) {
    const msg = body?.error?.message || res.statusText;
    throw new Error(msg);
  }
  return body;
}

function pill(status) {
  return `<span class="pill ${status || "unknown"}">${status || "unknown"}</span>`;
}

async function refreshHealth() {
  try {
    await api("/ready");
    $("health-pill").className = "pill ok";
    $("health-pill").textContent = "docker ready";
  } catch (err) {
    $("health-pill").className = "pill Failed";
    $("health-pill").textContent = "docker unavailable";
  }
}

async function loadCatalog() {
  const data = await api("/v1/catalog");
  const root = $("catalog");
  root.innerHTML = (data.services || []).map((s) => `
    <div class="card ${s.name === "redis" ? "active" : ""}" data-service="${s.name}">
      <strong>${s.name}</strong>
      <div class="meta">${s.spec.image}</div>
    </div>`).join("");
  root.querySelectorAll(".card").forEach((el) => {
    el.addEventListener("click", () => {
      root.querySelectorAll(".card").forEach((c) => c.classList.remove("active"));
      el.classList.add("active");
      $("service-select").value = el.dataset.service;
    });
  });
}

function renderTenant(t) {
  const conn = t.credentials?.connection_string
    ? `<div class="conn">${t.credentials.connection_string}</div>`
    : "";
  const replicas = (t.instances || []).map((r) =>
    `<span class="meta">r${r.index} ${r.endpoint} (${r.status})</span>`
  ).join(" · ");
  const events = (t.events || []).slice(-4).reverse().map((e) =>
    `<li>${e.type}: ${e.message}</li>`
  ).join("");
  return `
    <article class="tenant" data-id="${t.id}">
      <header>
        <div>
          <strong>${t.name}</strong>
          <div class="meta">${t.id} · ${t.service} · ${t.isolation} · desired ${t.replicas}</div>
        </div>
        ${pill(t.status)}
      </header>
      <div class="meta">${t.message || ""}</div>
      ${conn}
      <div>${replicas}</div>
      <ul class="events">${events}</ul>
      <div class="actions">
        <button data-act="start">Start</button>
        <button data-act="stop" class="ghost">Stop</button>
        <button data-act="scale-up" class="ghost">Scale +</button>
        <button data-act="scale-down" class="ghost">Scale −</button>
        <button data-act="delete" class="danger">Delete</button>
      </div>
    </article>`;
}

async function loadTenants() {
  const data = await api("/v1/tenants");
  const list = data.tenants || [];
  $("tenants").innerHTML = list.length
    ? list.map(renderTenant).join("")
    : `<p class="meta">No tenants yet. Provision Redis to see dedicated isolation in action.</p>`;
}

$("refresh-btn").addEventListener("click", loadTenants);

$("tenants").addEventListener("click", async (ev) => {
  const btn = ev.target.closest("button[data-act]");
  if (!btn) return;
  const card = btn.closest(".tenant");
  const id = card.dataset.id;
  const act = btn.dataset.act;
  btn.disabled = true;
  try {
    if (act === "start") await api(`/v1/tenants/${id}/start`, { method: "POST" });
    if (act === "stop") await api(`/v1/tenants/${id}/stop`, { method: "POST" });
    if (act === "delete") await api(`/v1/tenants/${id}`, { method: "DELETE" });
    if (act === "scale-up" || act === "scale-down") {
      const current = card.querySelector(".meta").textContent;
      const match = current.match(/desired (\d+)/);
      let n = match ? parseInt(match[1], 10) : 1;
      n = act === "scale-up" ? n + 1 : Math.max(1, n - 1);
      await api(`/v1/tenants/${id}/scale`, { method: "POST", body: JSON.stringify({ replicas: n }) });
    }
    await loadTenants();
  } catch (err) {
    alert(err.message);
  } finally {
    btn.disabled = false;
  }
});

$("provision-form").addEventListener("submit", async (ev) => {
  ev.preventDefault();
  const fd = new FormData(ev.target);
  const payload = {
    name: fd.get("name"),
    service: fd.get("service"),
    replicas: Number(fd.get("replicas") || 1),
  };
  if (payload.service === "custom") {
    if (!generatedSpec) {
      alert("Generate a spec with the agent first.");
      return;
    }
    payload.spec = generatedSpec;
  }
  const btn = $("provision-btn");
  btn.disabled = true;
  btn.textContent = "Provisioning…";
  try {
    await api("/v1/tenants", { method: "POST", body: JSON.stringify(payload) });
    await loadTenants();
  } catch (err) {
    alert(err.message);
  } finally {
    btn.disabled = false;
    btn.textContent = "Provision";
  }
});

$("generate-btn").addEventListener("click", async () => {
  const btn = $("generate-btn");
  btn.disabled = true;
  try {
    const out = await api("/v1/agent/generate", {
      method: "POST",
      body: JSON.stringify({
        source: $("agent-source").value,
        content: $("agent-input").value,
      }),
    });
    generatedSpec = out.spec;
    $("agent-out").classList.remove("hidden");
    $("agent-out").textContent = JSON.stringify(out, null, 2);
    $("use-spec-btn").disabled = false;
  } catch (err) {
    alert(err.message);
  } finally {
    btn.disabled = false;
  }
});

$("use-spec-btn").addEventListener("click", () => {
  $("service-select").value = "custom";
  document.querySelectorAll(".card").forEach((c) => c.classList.remove("active"));
});

$("agent-input").value = `FROM redis:7-alpine
EXPOSE 6379
VOLUME /data
`;

refreshHealth();
loadCatalog().catch((err) => console.warn(err));
loadTenants().catch((err) => console.warn(err));
setInterval(loadTenants, 4000);
setInterval(refreshHealth, 8000);
