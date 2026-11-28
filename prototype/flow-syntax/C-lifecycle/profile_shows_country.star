"""PROTOTYPE: throwaway. Candidate C: declared header + lifecycle functions.

A new customer's profile shows the country they signed up with.

Helper load path: "@helpers/..." (explicit root alias; leaves room for
"@org/..." or other roots later without ambiguity).
Setup is its own function: anything failing in setup() is `error`
(could not judge), anything failing in verify() is `fail`.
"""

load("@helpers/customers.star", "create_customer")

flow(surfaces = ["api", "admin"])

def setup(ctx, s):
    return create_customer(ctx, s.admin, country = "FR")

def verify(ctx, s, customer):
    ctx.step("Profile shows France")
    res = s.api.get("/customers/%s/profile" % customer["id"])
    expect(res.json(), "profile").to_contain({"country": "FR"})
