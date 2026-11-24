import { fireEvent, render, screen, waitFor } from "@testing-library/react";
import { afterEach, expect, it, vi } from "vitest";
import { DrayageMovements } from "./DrayageMovements";

afterEach(() => { vi.unstubAllGlobals(); vi.restoreAllMocks(); });

it("submits a driver movement with a stable retry key and no identity fields", async () => {
  const postBodies: string[] = [];
  let attempts = 0;
  vi.stubGlobal("fetch", vi.fn(async (_url: string, init?: RequestInit) => {
    if (init?.method === "POST") {
      postBodies.push(String(init.body)); attempts++;
      return new Response("{}", { status: attempts === 1 ? 503 : 201 });
    }
    return new Response(JSON.stringify({ movements: [] }), { status: 200 });
  }));
  render(<DrayageMovements />);
  fireEvent.change(screen.getByLabelText("Número de contenedor"), { target: { value: "ABCD1234567" } });
  fireEvent.click(screen.getByRole("button", { name: "Registrar movimiento" }));
  await screen.findByText(/Puedes reintentar/);
  fireEvent.click(screen.getByRole("button", { name: "Registrar movimiento" }));
  await screen.findByText("Movimiento registrado.");
  expect(postBodies).toHaveLength(2);
  expect(JSON.parse(postBodies[0])).toEqual(JSON.parse(postBodies[1]));
  expect(JSON.parse(postBodies[0])).not.toHaveProperty("person_id");
  expect(JSON.parse(postBodies[0])).not.toHaveProperty("company_id");
});

it("removes the container input for a movement without a container", async () => {
  vi.stubGlobal("fetch", vi.fn(async () => new Response(JSON.stringify({ movements: [] }), { status: 200 })));
  render(<DrayageMovements />);
  fireEvent.change(screen.getByLabelText("Tipo de movimiento"), { target: { value: "YARD_TO_PORT_NO_CONTAINER" } });
  expect(screen.queryByLabelText("Número de contenedor")).not.toBeInTheDocument();
  await waitFor(() => expect(fetch).toHaveBeenCalled());
});
