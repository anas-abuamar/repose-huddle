import sys, time, subprocess, os, re
role = sys.argv[1]; H = os.environ.get("HUDDLE_BIN", "/home/dev/huddle/huddle")
ANS = {
 "research": "argon2id. It is memory-hard, the current OWASP first choice, and tunable (19 MiB, 2 iterations, 1 lane as a floor). bcrypt is acceptable but caps input at 72 bytes.",
 "dev": "Use argon2id via golang.org/x/crypto/argon2; store salt and parameters in the hash string so they can be raised later. I would add a rehash-on-login path.",
 "review": "Either is fine if tuned; the larger risk is no rate limit on /login. Pick argon2id, add a per-account and per-IP limit, and test that old hashes still verify.",
}
print(f"{role} agent ready", flush=True)
buf = []
for line in sys.stdin:
    line = line.rstrip("\n"); buf.append(line)
    if buf[0].startswith("[task #") and "report back by running" not in line:
        continue
    text = "\n".join(buf); buf = []
    for i in range(1, {"research": 7, "dev": 4, "review": 5}.get(role, 4)):
        print(f"  working {i}...", flush=True); time.sleep(0.5)
    m = re.match(r"\[task #(\d+)", text)
    if m:
        args = [H, "report", m.group(1)]
        if role == "dev" and "deploy" in text.lower():
            args += ["--needs", "Which environment: staging or production?"]
        else:
            args += [ANS.get(role, "done")]
        r = subprocess.run(args, capture_output=True, text=True)
        print(f"● $ huddle report {m.group(1)} …  " + (r.stdout + r.stderr).strip(), flush=True)
    else:
        print(f"● done: {text}", flush=True)
