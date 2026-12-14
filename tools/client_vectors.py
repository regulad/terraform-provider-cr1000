"""Write internal/client/testdata/vectors.json from verizon_router_client's own
sign-in hashing, the oracle the Go client's tests check against.

Usage: python3 -I -B tools/client_vectors.py <verizon_router_client checkout>

It takes arc_md5, luci_username, luci_password and _js_8bit_bytes from
src/verizon_router_client/cr1000a.py by their source alone, so the module's
other imports (requests) aren't needed, and runs them on fixed, made-up
inputs. Nothing here is a real password or token.
"""

import ast
import hashlib
import json
import pathlib
import sys

source = pathlib.Path(sys.argv[1], "src", "verizon_router_client", "cr1000a.py").read_text(encoding="utf-8")
wanted = {"_js_8bit_bytes", "arc_md5", "luci_username", "luci_password"}
tree = ast.parse(source)
module = ast.Module(body=[n for n in tree.body if isinstance(n, ast.FunctionDef) and n.name in wanted], type_ignores=[])
scope = {"hashlib": hashlib}
exec(compile(module, "cr1000a.py", "exec"), scope)  # noqa: S102 - the oracle's own functions

cases = []
for password in ["correct horse battery", "pässwörd", "", "12345678901234567890123456789012"]:
    for token in ["", "0123456789abcdef0123456789abcdef", "ffffffffffffffffffffffffffffffff"]:
        cases.append({
            "password": password,
            "token": token,
            "arc_md5": scope["arc_md5"](password),
            "luci_password": scope["luci_password"](password, token),
        })
out = {"luci_username_admin": scope["luci_username"]("admin"), "cases": cases}
target = pathlib.Path(__file__).resolve().parent.parent / "internal" / "client" / "testdata" / "vectors.json"
target.write_text(json.dumps(out, indent=2, ensure_ascii=False) + "\n", encoding="utf-8")
print(f"wrote {len(cases)} cases to {target}")
