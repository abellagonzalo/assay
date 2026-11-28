"""PROTOTYPE: throwaway. Candidate A: module convention.

The admin CLI creates a user and refuses a duplicate.
"""

surfaces = ["shell"]

def run(ctx, shell):
    ctx.step("CLI reports a version")
    res = shell.run("acme --version")
    expect(res.stdout, "version output").to_match(r"^acme \d+\.\d+\.\d+")

    ctx.step("Create a user")
    name = ctx.uid("user")
    res = shell.run("acme users create --name %s --output json" % name)
    expect(json.decode(res.stdout), "created user").to_contain({"name": name, "active": True})

    ctx.step("Creating the same user again is rejected")
    res = shell.run("acme users create --name %s" % name, check = False)
    expect(res.exit_code, "duplicate exit code").to_equal(3)
    expect(res.stderr, "duplicate error").to_contain("already exists")
