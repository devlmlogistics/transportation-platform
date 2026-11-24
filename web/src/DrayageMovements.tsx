import { useCallback, useEffect, useRef, useState } from "react";

type Movement = { id: string; movement_type: string; container_number: string; observations: string; status: string; recorded_at: string };
const options = [
  ["PORT_TO_YARD_FULL", "Puerto → Yarda con contenedor lleno"],
  ["YARD_TO_PORT_EMPTY", "Yarda → Puerto con contenedor vacío"],
  ["YARD_TO_PORT_NO_CONTAINER", "Yarda → Puerto sin contenedor"],
] as const;

function csrfToken(): string {
  return document.cookie.split(";").map((entry) => entry.trim()).find((entry) => entry.startsWith("tp_csrf="))?.slice(8) ?? "";
}

export function DrayageMovements() {
  const [type, setType] = useState<string>(options[0][0]);
  const [container, setContainer] = useState("");
  const [observations, setObservations] = useState("");
  const [items, setItems] = useState<Movement[]>([]);
  const [message, setMessage] = useState("");
  const [busy, setBusy] = useState(false);
  const pending = useRef<{ key: string; payload: string } | null>(null);
  const refresh = useCallback(async () => {
    const response = await fetch("/api/v1/driver/movements", { credentials: "include", cache: "no-store" });
    if (!response.ok) throw new Error("history unavailable");
    const result = await response.json() as { movements?: Movement[] };
    if (!Array.isArray(result.movements)) throw new Error("invalid history");
    setItems(result.movements);
  }, []);
  useEffect(() => { void refresh().catch(() => setMessage("No se pudo cargar el historial.")); }, [refresh]);
  async function submit(event: React.FormEvent<HTMLFormElement>) {
    event.preventDefault();
    const payload = JSON.stringify({ type, container_number: type === "YARD_TO_PORT_NO_CONTAINER" ? "" : container, observations });
    if (!pending.current || pending.current.payload !== payload) pending.current = { key: crypto.randomUUID(), payload };
    setBusy(true); setMessage("");
    try {
      const response = await fetch("/api/v1/driver/movements", { method: "POST", credentials: "include", headers: { "Content-Type": "application/json", "X-CSRF-Token": csrfToken() }, body: JSON.stringify({ ...JSON.parse(payload) as object, idempotency_key: pending.current.key }) });
      if (!response.ok) throw new Error("movement unavailable");
      pending.current = null; setContainer(""); setObservations("");
      setMessage("Movimiento registrado.");
      try { await refresh(); } catch { setMessage("Movimiento registrado. No se pudo actualizar el historial."); }
    } catch { setMessage("No se pudo registrar el movimiento. Puedes reintentar."); }
    finally { setBusy(false); }
  }
  return <section className="mt-6 rounded-2xl bg-white p-5 shadow-xl" aria-label="Movimientos Drayage">
    <h2 className="text-xl font-bold">Registrar movimiento</h2>
    <form onSubmit={(event) => void submit(event)} className="mt-4 grid gap-4">
      <label className="grid gap-1 font-semibold">Tipo de movimiento<select className="min-h-12 rounded border p-2" value={type} onChange={(event) => setType(event.target.value)}>{options.map(([value, label]) => <option key={value} value={value}>{label}</option>)}</select></label>
      {type !== "YARD_TO_PORT_NO_CONTAINER" && <label className="grid gap-1 font-semibold">Número de contenedor<input className="min-h-12 rounded border p-2" required maxLength={64} value={container} onChange={(event) => setContainer(event.target.value)} /></label>}
      <label className="grid gap-1 font-semibold">Observaciones<textarea className="rounded border p-2" maxLength={2000} value={observations} onChange={(event) => setObservations(event.target.value)} /></label>
      <button className="min-h-12 rounded bg-teal-700 px-4 font-bold text-white disabled:opacity-50" disabled={busy}>{busy ? "Registrando…" : "Registrar movimiento"}</button>
    </form>
    <p role="status" className="mt-3">{message}</p>
    <h3 className="mt-6 text-lg font-bold">Mis movimientos</h3>
    <ul className="mt-3 grid gap-3">{items.map((item) => <li className="rounded border p-3" key={item.id}><strong>{options.find(([value]) => value === item.movement_type)?.[1] ?? item.movement_type}</strong><p>{item.container_number || "Sin contenedor"}</p><p>{new Date(item.recorded_at).toLocaleString()} · {item.status}</p>{item.observations && <p>{item.observations}</p>}</li>)}</ul>
  </section>;
}

export function DrayageForDriver({ refreshKey }: { refreshKey: number }) {
  const [allowed, setAllowed] = useState(false);
  useEffect(() => {
    const controller = new AbortController();
    setAllowed(false);
    void fetch("/api/v1/driver/auth/me", { credentials: "include", cache: "no-store", signal: controller.signal })
      .then(async (response) => response.ok ? await response.json() as { session_policy?: string } : null)
      .then((session) => setAllowed(session?.session_policy === "DRIVER")).catch(() => undefined);
    return () => controller.abort();
  }, [refreshKey]);
  return allowed ? <DrayageMovements /> : null;
}
