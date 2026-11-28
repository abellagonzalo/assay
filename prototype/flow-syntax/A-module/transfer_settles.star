"""PROTOTYPE: throwaway. Candidate A: module convention.

A transfer created over HTTP settles and books two balanced ledger entries.

Shape: top-level metadata assignments + `def run(ctx, <surfaces>)`.
Surfaces are bound to parameters BY NAME. Steps are flat:
each ctx.step() closes the previous one.
"""

surfaces = ["api", "db"]
timeout = "2m"
tags = ["payments"]

def run(ctx, api, db):
    ctx.step("Create a transfer of 10.00 EUR")
    ref = ctx.uid("tr")
    res = api.post("/transfers", json = {"reference": ref, "amount": "10.00", "currency": "EUR"})
    transfer_id = res.json()["id"]
    expect(res.status, "status of create").to_equal(201)

    ctx.step("Wait until the transfer is settled")
    poll(
        lambda: db.query("select status from transfers where id = :id", id = transfer_id),
        until = lambda r: r.rows and r.rows[0]["status"] == "SETTLED",
        timeout = 60,
    )

    ctx.step("Ledger has two balanced entries")
    entries = db.query("select side, amount from ledger_entries where transfer_id = :id", id = transfer_id)
    expect(entries.row_count, "ledger entry count").to_equal(2)
    expect(entries.rows, "ledger entries").to_contain({"side": "DEBIT", "amount": "10.00"})
    expect(entries.rows, "ledger entries").to_contain({"side": "CREDIT", "amount": "10.00"})
