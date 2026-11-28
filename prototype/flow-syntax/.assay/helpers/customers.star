"""PROTOTYPE: throwaway. Helper shared by all three candidates.

Creates a customer through the admin API (outside the system under test)
and registers its deletion as cleanup.
"""

def create_customer(ctx, admin, country = "DE"):
    """Create a staging customer and schedule its deletion.

    Returns the customer dict as returned by the admin API.
    """
    email = "%s@example.test" % ctx.uid("cust")
    res = admin.post("/customers", json = {"email": email, "country": country})
    customer = res.json()
    ctx.defer(lambda: admin.delete("/customers/%s" % customer["id"]))
    return customer
