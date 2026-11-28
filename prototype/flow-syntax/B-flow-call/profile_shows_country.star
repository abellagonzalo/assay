"""PROTOTYPE: throwaway. Candidate B: one flow() call, steps as callbacks.

Helper load path: label style rooted at .assay/ ("//helpers/...").
Setup is a separate `setup=` list, reported apart from the verified steps.
"""

load("//helpers/customers.star", "create_customer")

def _customer(ctx, s):
    ctx.state["customer"] = create_customer(ctx, s.admin, country = "FR")

def _profile(ctx, s):
    res = s.api.get("/customers/%s/profile" % ctx.state["customer"]["id"])
    expect(res.json(), "profile").to_contain({"country": "FR"})

flow(
    name = "A new customer's profile shows the country they signed up with",
    surfaces = ["api", "admin"],
    setup = [step("Create a French customer", _customer)],
    steps = [step("Profile shows France", _profile)],
)
