"""PROTOTYPE: throwaway. Candidate A: module convention.

A new customer's profile shows the country they signed up with.

Helper load path: relative to .assay/helpers/ (no prefix).
Setup is just a step marked kind="setup".
"""

load("customers.star", "create_customer")

surfaces = ["api", "admin"]

def run(ctx, api, admin):
    ctx.step("Create a French customer", kind = "setup")
    customer = create_customer(ctx, admin, country = "FR")

    ctx.step("Profile shows France")
    res = api.get("/customers/%s/profile" % customer["id"])
    expect(res.json(), "profile").to_contain({"country": "FR"})
