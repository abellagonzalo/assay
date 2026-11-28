"""PROTOTYPE: throwaway. Candidate B: one flow() call, steps as callbacks.

Also shows several flows in one file: B makes that natural (each flow()
call registers one flow), which is exactly the question to react to.
"""

def _version(ctx, s):
    res = s.shell.run("acme --version")
    expect(res.stdout, "version output").to_match(r"^acme \d+\.\d+\.\d+")

def _create(ctx, s):
    ctx.state["name"] = ctx.uid("user")
    res = s.shell.run("acme users create --name %s --output json" % ctx.state["name"])
    expect(json.decode(res.stdout), "created user").to_contain({"name": ctx.state["name"], "active": True})

def _duplicate(ctx, s):
    res = s.shell.run("acme users create --name %s" % ctx.state["name"], check = False)
    expect(res.exit_code, "duplicate exit code").to_equal(3)
    expect(res.stderr, "duplicate error").to_contain("already exists")

flow(
    name = "CLI reports a version",
    surfaces = ["shell"],
    steps = [step("CLI reports a version", _version)],
)

flow(
    name = "The admin CLI creates a user and refuses a duplicate",
    surfaces = ["shell"],
    steps = [
        step("Create a user", _create),
        step("Creating the same user again is rejected", _duplicate),
    ],
)
