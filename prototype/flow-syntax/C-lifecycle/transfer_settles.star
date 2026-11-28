"""PROTOTYPE: throwaway. Candidate C: declared header + lifecycle functions.

A transfer created over HTTP settles and books two balanced ledger entries.

Shape: one bare `flow(...)` header (metadata only, no code), then fixed
lifecycle functions the engine calls: optional `setup(ctx, s)` returning a
value, and `verify(ctx, s, data)`. Surfaces arrive as one struct `s`, so
adding a surface never changes a signature. Steps inside are flat.
The module docstring IS the flow's description (read from the AST).
"""

flow(surfaces = ["api", "db"], timeout = "2m", tags = ["payments"])

def verify(ctx, s, data):
    ctx.step("Create a transfer of 10.00 EUR")
    res = s.api.post("/transfers", json = {"reference": ctx.uid("tr"), "amount": "10.00", "currency": "EUR"})
    expect(res.status, "status of create").to_equal(201)
    transfer_id = res.json()["id"]

    ctx.step("Wait until the transfer is settled")
    poll(
        lambda: s.db.query("select status from transfers where id = :id", id = transfer_id),
        until = lambda r: r.rows and r.rows[0]["status"] == "SETTLED",
        timeout = 60,
    )

    ctx.step("Ledger has two balanced entries")
    entries = s.db.query("select side, amount from ledger_entries where transfer_id = :id", id = transfer_id)
    expect(entries.row_count, "ledger entry count").to_equal(2)
    expect(entries.rows, "ledger entries").to_contain({"side": "DEBIT", "amount": "10.00"})
    expect(entries.rows, "ledger entries").to_contain({"side": "CREDIT", "amount": "10.00"})
