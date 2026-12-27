// installCommand is what upgrades an installation of the installer. It always names the folder: the core does not
// know whose home the person who runs it has, and in another one the installer would start a second Charter.
export function installCommand(folder: string): { shell: "sh" | "powershell"; text: string } {
  if (/^([a-z]:[\\/]|\\\\)/i.test(folder))
    return { shell: "powershell", text: `& ([scriptblock]::Create((irm https://charterhq.io/install.ps1))) -Dir '${folder.replaceAll("'", "''")}'` };
  return { shell: "sh", text: `curl -fsSL https://charterhq.io/install.sh | sh -s -- --dir '${folder.replaceAll("'", `'\\''`)}'` };
}
