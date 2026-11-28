"""PROTOTYPE: throwaway. Candidate B: one flow() call, steps as callbacks.

Shape: everything is declared in a single flow(...) value. Each step is a
(title, function) pair; the engine calls them in order, so a step's
boundaries are exact. State passes between steps through a `state` dict
because each step is its own function.
"""

def _create(ctx, s):
    res = s.api.post("/transfers", json = {"reference": ctx.uid("tr"), "amount": "10.00", "currency": "EUR"})
    expect(res.status, "status of create").to_equal(201)
    ctx.state["transfer_id"] = res.json()["id"]

def _settled(ctx, s):
    poll(
        lambda: s.db.query("select status from transfers where id = :id", id = ctx.state["transfer_id"]),
        until = lambda r: r.rows and r.rows[0]["status"] == "SETTLED",
        timeout = 60,
    )

def _ledger(ctx, s):
    entries = s.db.query("select side, amount from ledger_entries where transfer_id = :id", id = ctx.state["transfer_id"])
    expect(entries.row_count, "ledger entry count").to_equal(2)
    expect(entries.rows, "ledger entries").to_contain({"side": "DEBIT", "amount": "10.00"})
    expect(entries.rows, "ledger entries").to_contain({"side": "CREDIT", "amount": "10.00"})

flow(
    name = "A transfer settles and books two balanced ledger entries",
    surfaces = ["api", "db"],
    timeout = "2m",
    tags = ["payments"],
    steps = [
        step("Create a transfer of 10.00 EUR", _create),
        step("Wait until the transfer is settled", _settled),
        step("Ledger has two balanced entries", _ledger),
    ],
)
