# Reporting a security hole

Please don't open an issue for it, because everybody can read those. Report it privately
instead: on this repository's page on GitHub, choose **Security**, then **Report a
vulnerability**. Only you and the maintainer see what you write there.

Say which version you have, what somebody could do with it, and how to try it out. Leave out
your own passwords, recovery sheets, invitations and addresses.

Spareshelf is made by one person, so an answer can take a while. Only the newest version gets
corrections.

A hole in [restic](https://github.com/restic/restic/security), which makes the backups, belongs
there. If you aren't sure which of the two it is, report it here.

## What Spareshelf can't protect you from

- **Whoever controls your Windows account.** A program that runs as you can open what
  Spareshelf has stored, passwords included, and can delete the backups that this PC can
  delete.
- **Whoever has your recovery sheet**, or an invitation together with its code.
- **Whoever runs your storage** can't read your files, but can delete all of them.
