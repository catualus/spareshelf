# Spareshelf

Spareshelf backs up your folders by itself, encrypted, to storage you choose: a USB
drive, a NAS, a server, or rented space online. It is a free Windows app, and it needs
no account with anybody.

You pick the folders and the storage. Spareshelf does the rest in the background, and its
first page says in plain words whether your files are safe, and what to do if not.

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/pictures/home-dark.png">
  <img src="docs/pictures/home-light.png" alt="Spareshelf's first page. It says that everything is backed up, how old the newest copy of each folder is, and how many copies there are and where.">
</picture>

*The folders and files in these pictures are made up.*

> [!IMPORTANT]
> **Don't let one backup be your only copy.** For anything you can't replace, keep three
> copies, on two different devices, one of them away from home. Spareshelf can send a folder
> to several storages and counts the copies for you, but it can't make up for a copy that
> was never made.

## What it does

- **Backs up on a schedule.** Every hour, unless you choose otherwise. Only what is new or
  changed is sent.
- **Keeps older versions.** You can get a file back as it was last week, not only as it is
  now.
- **Encrypts everything before it leaves your PC.** Whoever runs the storage can't read
  your files, or see what they are called. [What they can see](#privacy)
- **Gives files back.** A single file, an older version, or a whole folder; where it was,
  or somewhere else. If a restore is cut off, you can have it go on within a week.
- **Checks what is stored.** Every week it reads back another eighth of it, so all of it
  within about two months, as long as the storage is there. It tells you when something is
  damaged, and can repair what is still on your PC or in other storage.
- **Frees up space.** It can archive a folder you rarely need: the files leave your PC and
  stay in storage until you want them back. [What to know before](#archiving)
- **Gives somebody else a space of their own** on your NAS, server or rented storage. You
  say how big it is, and you can't read what they keep there.
  [How that works](docs/space-for-others.md)

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/pictures/versions-dark.png">
  <img src="docs/pictures/versions-light.png" alt="Four versions of one file, from today back to two weeks ago. Each can be looked at, saved as a copy, or put back.">
</picture>

## Where backups can go

<picture>
  <source media="(prefers-color-scheme: dark)" srcset="docs/pictures/add-storage-dark.png">
  <img src="docs/pictures/add-storage-light.png" alt="The page where you add storage: a drive or folder, a NAS, a Hetzner Storage Box, a server, S3 storage, or an invitation from somebody who gives you room on theirs.">
</picture>

| | What you need |
|---|---|
| **Drive or folder** | A USB drive or a second disk. The quickest way to start. New backups are made only while the drive is plugged in. |
| **NAS or shared folder** | A folder on a NAS or on another PC at home. |
| **Hetzner Storage Box** | The user name and the password of the box, with "External reachability" switched on. |
| **Server (SFTP)** | Any server you sign in to over SSH, with a password or a key. |
| **S3 storage** | A bucket at Amazon, Backblaze, Wasabi, Cloudflare or others, and a key for it. |

If most of this means nothing to you, start with a USB drive. You can add other storage later.

With rented storage, the weekly check is a download too. Some providers charge for that. You
can change how often it runs in Settings.

## Getting started

You need Windows 10 or 11 on a 64-bit PC. Spareshelf also uses two parts of Windows that
nearly every PC has already: Microsoft Edge WebView2, and for a Storage Box or a server the
OpenSSH Client. If one is missing, it says so. You don't need to be an administrator, except
to add one of those. On a Windows 10 that hasn't been updated for years, a server takes a key
but no password.

1. **Install it.** Open the [releases](../../releases). Under **Assets**, download the file
   that begins with `Spareshelf-Setup` and ends with `.exe`, and run it. It is not signed yet,
   so your browser may ask whether to keep it, and Windows warns that it doesn't know the
   publisher. To go on, choose **More info**, then **Run anyway**. If Smart App Control
   blocks it, there is no such choice, and you can't use Spareshelf on that PC yet.
2. **Look at what will be backed up**, under **Folders**. Documents, Desktop and Pictures
   are there from the start. Switch off what you don't want, and
   [mind OneDrive](#onedrive-and-other-clouds).

   <picture>
     <source media="(prefers-color-scheme: dark)" srcset="docs/pictures/folders-dark.png">
     <img src="docs/pictures/folders-light.png" alt="The list of folders. Each has a switch, how often it is backed up, when that last happened, and a button to do it now.">
   </picture>

3. **Choose Add storage**, and say where your backups should go. The first backup then begins
   by itself. It can take hours, and you can go on using the PC.
4. **Save the recovery sheet**, and not only on this PC. It is a text file: print it, or put
   it on a USB stick that you keep somewhere else. Never leave it on the drive that has the
   backups, because whoever finds that could then read them.
5. **Try getting something back.** Under **Files**, select a file and choose **Save a copy…**.
   That puts it in a folder you choose and leaves your own alone.

### The recovery sheet

Every storage has a sheet of its own, with its address, how to sign in, and the password that
opens your backups. Spareshelf makes that password on your PC and sends it to nobody. You can
type one of your own instead, but Spareshelf's is too long to guess.

**If your PC is gone and you have no recovery sheet, nobody can open your backups.** Not you,
not whoever runs the storage, and not the people who make Spareshelf. Whoever finds the sheet
can read your backups, so keep it where you keep other important papers.

There is one other way: a USB stick made under **Keys** with the storage passwords on it. **It
opens only with the vault password that you choose for it.** Spareshelf never saves that one,
so write it down, and keep it apart from the stick.

Two things are not on it:

- **A NAS:** Spareshelf doesn't know the user name and password you sign in to it with. There is
  room for you to write them in.
- **A server that you sign in to with an SSH key:** the key stays on your PC. Make sure that
  you can get into the server without it.

### On a new PC

Install Spareshelf, choose **Add storage**, and type in what is on the sheet. After that,
everything in your backups is under **Files**.

### Updating and removing it

- **To update**, run the setup of the newer version. Your folders, passwords and backups stay
  as they are.
- **To remove it**, uninstall it in Windows' Settings, under Apps. Your backups stay where they
  are. You are asked whether to delete the settings and the passwords as well: say **No**, unless
  the recovery sheet of every storage is saved somewhere else than on this PC.

What it keeps on your PC, and where, is in [INSTALL.md](INSTALL.md#what-the-installer-does).

## Good to know

- **Backups are made only while Spareshelf runs.** So leave "Start Spareshelf when I sign in"
  ticked in the setup. It is also a switch in Settings. Closing the window leaves Spareshelf
  running in the notification area. If your PC was off, it catches up once you have signed in.
- **Files in use are a weak spot.** A file that a program keeps locked is left out; Spareshelf
  says so and tries again next time. Others, such as many databases, can be read while they
  are in use. They are in the backup, but may be damaged there, and Spareshelf can't tell. Close
  such a program now and then, or have it export its data into a folder that is backed up.
- **A file counts as changed when its size or date does.** A few programs keep both as they
  were. VeraCrypt does that with its containers, unless you switch it off there. Such changes
  are not backed up.
- **Some things are left out on purpose**, such as temporary files and what programs can make
  again. You see the list when you add a folder. For one that is there already, it is on the
  folder's page under **Edit**, beside "Left out".
- **Old backups are deleted once a month.** For most folders Spareshelf keeps one a day for 7
  days, one a week for 4 weeks and one a month for 12 months. So a file that you delete on
  your PC is gone from the backups too after about a year, and sooner if it was there for only
  a few days. How much is kept goes by the folder's **Importance**, which is on its page under
  **Edit**: more for critical ones, and only the newest backup for bulk ones.
- **A backup doesn't stop a virus by itself.** If somebody takes over your PC, they can
  delete backups that the PC can delete. A drive that isn't plugged in, or storage that
  keeps older states of itself, is safe from that.

### OneDrive and other clouds

Files that are only online are downloaded to your PC for the first backup, and then take up
room there. That goes for Documents, Desktop and Pictures as well, which many PCs keep in
OneDrive. If you don't want that, say so before you add storage: under **Folders**, open the
folder, choose **Edit**, then **Show** beside "Left out", and tick the files that are only
online. They are in no backup then.

### Archiving

Under **Folders**, open the **…** menu of a folder and choose **Free space**. That takes files
off your PC, so Spareshelf is careful with it:

1. It reads every file afresh and stores it in each storage that you chose for the folder.
2. It compares what each of them has with what is on your PC, and checks that none of the
   stored data is missing or cut short. It doesn't download it all again to compare it.
3. Only then are the files deleted. A file stays on your PC if it changed in the meantime, or
   if one of those storages doesn't have it.

Three things to know before:

- **The archive may then be the only copy you have.** Keep another one of anything you can't
  replace.
- **If the folder is in OneDrive, its files are deleted from OneDrive and from your other
  devices too.**
- **What the folder leaves out is in no storage.** Spareshelf asks whether to delete that as
  well, and nothing brings it back. Only the thumbnails and folder settings that Windows makes
  go without a question of their own.

## Privacy

Spareshelf has no telemetry, no advertising and no account. It connects to the storage you add,
and to the spaces you gave others on it.

There are three exceptions:

- **New versions.** Once a day Spareshelf asks GitHub for the number of its newest version, and
  Home says so if there is one. It downloads and installs nothing. GitHub sees your internet
  address, as every website does, and nothing about you or your backups. You can switch it off
  in Settings.
- **Monitoring, if you switch it on.** In Settings you can enter the address of a service such
  as Healthchecks.io, which then writes to you when backups stop. While Spareshelf runs, it tells
  that service every half hour how many folders are fine, how old the newest backup is, and
  what is wrong, with the names of your folders and storage. No file names are sent.
- **The window** is drawn by Microsoft Edge WebView2, a part of Windows, which now and then
  asks Microsoft for its own settings and updates.

**Whoever runs your storage** can't read your files or their names. They can see how much you
store and when, the login you use and the address you connect from, and they can delete all of
it. New storage that you add in Spareshelf doesn't tell them the name of your PC or of your
Windows account. These still can:

- **Storage set up with restic itself.** restic writes both names where they can be read. With
  a few S3 providers only restic can set the storage up, and then Spareshelf leaves it to
  restic.
- **An SSH key.** The line you add on the server for a key that Spareshelf made ends with
  "Spareshelf on" and the name of your PC, so that you know it again there. One you made yourself
  often ends with your account and your PC. You can change those words.
- **A NAS, or another PC whose shared folder you use.** It can see which PC and which account
  connects.

If you give somebody a space on your storage, the name you typed for yourself is there too.

**On your PC**, passwords are encrypted by Windows for your account. If you sign in to a server
with an SSH key, that is an ordinary file in your `.ssh` folder.

## You are not tied to it

The backups are made by [restic](https://restic.net), a free and widely used program that
comes with Spareshelf. They are ordinary restic backups, so you can open them on Windows, Mac
or Linux without Spareshelf. The commands for Windows are on your recovery sheet. Elsewhere,
restic takes the same address and password.

## Where it stands

Spareshelf is young. It is made and used by one person, and has run every day on one PC with a
Hetzner Storage Box. The other kinds of storage were tried with test servers and folders on
that PC, not yet with a real NAS, a real USB drive or a real S3 provider.

So try it with folders that you have a copy of elsewhere, and get a few files back before you
rely on it. If something goes wrong, please [report it](../../issues). The log is under
**Activity**, **View log**. Leave out passwords, and read through the log before you attach it:
it names your folders, your storage, your Windows account, and files that could not be read.
If you have found a security hole, [report it privately](SECURITY.md) instead.

There is no version for Mac or Linux, and it is in English only.

## Building it yourself

[INSTALL.md](INSTALL.md) says what you need and how it goes. In short:

```powershell
git clone https://github.com/catualus/spareshelf
cd spareshelf
.\build.ps1 -Package
```

If you want to help, see [CONTRIBUTING.md](CONTRIBUTING.md).

## Licence

Spareshelf is free software under the [MIT licence](LICENSE), which also means that it comes
without any warranty. restic has a [licence of its own](installer/restic-LICENSE.txt), and the
installer brings the licences of everything else that is in Spareshelf.
