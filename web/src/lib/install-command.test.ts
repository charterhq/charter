import assert from "node:assert/strict";
import { test } from "node:test";
import { installCommand } from "./install-command.ts";

test("the command names the folder", () => {
  const sh = "curl -fsSL https://charterhq.io/install.sh | sh -s -- --dir ";
  const ps = "& ([scriptblock]::Create((irm https://charterhq.io/install.ps1))) -Dir ";
  for (const [folder, shell, text] of [
    ["/home/olya/charter", "sh", `${sh}'/home/olya/charter'`],
    ["/srv/my charter", "sh", `${sh}'/srv/my charter'`],
    ["/srv/o'neil; rm -rf x", "sh", `${sh}'/srv/o'\\''neil; rm -rf x'`],
    ["C:\\Users\\olya\\charter", "powershell", `${ps}'C:\\Users\\olya\\charter'`],
    ["\\\\host\\share", "powershell", `${ps}'\\\\host\\share'`],
    ["d:/o'neil", "powershell", `${ps}'d:/o''neil'`],
  ])
    assert.deepEqual(installCommand(folder), { shell, text });
});
