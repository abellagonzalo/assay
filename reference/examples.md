## Examples

Each example assumes a config that declares `api` (type `http`), `db` (type `sql`), `shell` (type `terminal`) and a secret `api_token`, and each passes `assay check`.

### Create through the API, check the database, undo

```python
"""A paid order shows up in the database as PAID."""

def delete_customer(api, customer_id):
    api.delete("/customers/" + customer_id, check = False)

def setup(ctx, api):
    name = ctx.uid("cust")
    created = api.post("/customers", json = {"name": name})
    customer_id = created.json()["id"]
    ctx.defer(delete_customer, api, customer_id)
    return struct(customer_id = customer_id)

def verify(ctx, api, db, data):
    ctx.step("Pay an order")
    order = api.post("/orders", json = {"customer": data.customer_id, "sku": "A-1"})
    expect(order.status, "order created").to_equal(201)
    ctx.step("The order is stored as paid")
    rows = db.query("SELECT status FROM orders WHERE id = $1", [order.json()["id"]])
    expect(rows.row_count, "one row").to_equal(1)
    expect(rows.rows[0]["status"], "status").to_equal("PAID")
```

### Wait for something with poll

```python
"""An order becomes shipped within a minute."""

flow(timeout = "2m", tags = ["slow"])

def verify(ctx, api):
    ctx.step("Place an order")
    order_id = api.post("/orders", json = {"sku": "A-1"}).json()["id"]
    ctx.step("Wait for shipping")
    shipped = poll(
        lambda: api.get("/orders/" + order_id),
        until = lambda r: r.json()["status"] == "SHIPPED",
        timeout = "60s",
        interval = "2s",
    )
    expect(shipped.json(), "shipped order").to_contain({"status": "SHIPPED"})
```

### A negative path

```python
"""An unknown order is a 404 with an error message."""

def verify(ctx, api):
    ctx.step("Fetch a missing order")
    r = api.get("/orders/does-not-exist", check = False)
    expect(r.status, "status").to_equal(404)
    expect(r.text, "message").to_match("not found")
```

### Secrets and a command

```python
"""The CLI lists the orders the API holds."""

def verify(ctx, api, shell):
    ctx.step("Call the API with a token")
    authed = api.with_headers({"Authorization": "Bearer " + ctx.secret("api_token")})
    expect(authed.get("/orders").status, "authorised").to_equal(200)
    ctx.step("List them with the CLI")
    r = shell.run(["orders-cli", "list", "--json"], timeout = "20s")
    expect(r.json(), "orders").to_contain({"count": 0})
```
