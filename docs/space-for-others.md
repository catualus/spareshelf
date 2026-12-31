# A space for someone else

You give somebody part of your storage. They install Spareshelf, open your
invitation, and back up or archive into a space of their own. You decide how big
it is, and you can take it back. You cannot read what they keep in it.

It is for every kind of storage, not only Hetzner. Where a kind cannot do it,
Spareshelf says why, and what would make it possible.

This page says how it goes, and why it works the way it does. Not all of it is
built yet: what belongs to a later step is marked with its number, like this:
*(step 4)*. The steps are at the end, under [In which order](#in-which-order), and
the first three are done.

## How it goes

You:

1. In Settings, on your storage, choose **Give someone space**. Type a name and a
   size.
2. Spareshelf shows the steps for that kind of storage: how to make a login that
   reaches one folder and nothing else.
3. You type that login in. Spareshelf signs in with it and tests it (see below).
4. Spareshelf makes an **invitation**: a file, and a code. Send the file any way
   you like. Tell them the code by phone or in person, never along with the file.

They:

5. Install Spareshelf, choose Add storage and **I have an invitation**, open the
   file and type the code. Spareshelf says whose storage it is, where it is, how
   much room they get, and what you can and cannot do with their backups. Nothing
   is connected before they have agreed.
6. Spareshelf makes *their* backup password on *their* PC and has them save their
   recovery sheet before the first backup. After that it is like storage of
   their own, with the room that is left shown on Home.

**On a NAS it goes without a file.** Windows signs in there, and not Spareshelf, so
an invitation could not do it for them. Spareshelf looks at the folder you made for
them, leaves the size in it, and writes down for you what to tell them. They sign
in once in File Explorer and add it as "NAS or shared folder". The limit, the
warnings and the recovery sheet are the same.

The size is also in a small file beside their backups. So it holds for somebody
who types the login in by hand, or comes back with only their recovery sheet.

## Who can do what

| | You | They |
|---|---|---|
| Read their files, or see what they are called | No | Yes |
| See how much they store, and when | Yes | Yes |
| See or change your backups | Yes | No, and that is tested before there is an invitation |
| Decide how much fits in, stop it, or take it back | Yes | No |
| Delete their backups | Yes, at any time | Yes |
| Open their backups when the password is lost | No | Only with their recovery sheet |

## What you see, and what you can change

Settings has a page for it, **Spaces you gave**, as soon as there is one. For each
space it shows how much is in it, how many backups that is, and when the newest one
was made. It also says what needs you: somebody has more in it than you gave them, an
invitation ran out, their login doesn't work any more, or something else is in its
place. If part of what is there was put there with another program, it says that too.

What you can do there:

- **Change the size.** That counts from their next backup on. If you give less than
  they use, nothing is deleted, and nothing more is stored until there is room again.
- **Invite them again**, for another PC of theirs, or when the invitation got lost or
  ran out. On a NAS you see once more what to tell them.
- **Give them another login.** Change it where you made it, then type the new one in on
  this page. Their Spareshelf still has the old one, so Spareshelf offers you a new
  invitation. When they open that, their Spareshelf says that they have this space already,
  and takes the new login from it. Nobody has to tell or type a password.
- **Stop it.** From their next backup on nothing more goes in. What is there stays, and
  they can restore it. A backup that is running goes on to its end. You can let them
  store in it again at any time. Their Spareshelf asks at every backup that is due, and
  once a day when none is, so it finds out by itself. It tells them that you stopped it,
  and names what they archived there and nowhere else. That is what they would lose if
  you took the space back next.
- **Take it back.** That deletes everything in it. Spareshelf says how much that is and
  how new the last backup, offers to stop it first, so that they can still fetch what
  they need, and has you type their name.

To find all this out, Spareshelf looks into each space once a day, and when you open the
page. It uses *their* login for that, and keeps it on your PC, encrypted for your
Windows account. For a NAS it needs none. If you have to type it again, it is tested once
more: your own key opens their space too, and all of your backups with it, and it would
be in the next invitation.

If somebody has more in their space than you gave them, a notification says so once, and
Home does for as long as it is so. Home also says when something else is in the place of
a space, when its folder is gone, when taking one back did not get to the end, when
Spareshelf has not got into one for a week, and when it could not count all of it.

### When you take a space back

- **Nothing more goes in from the moment you confirm it.** Spareshelf may have to wait
  for its turn, because something else is running on your PC. As long as nothing is
  deleted you can call it off, and they have the space again as it was.
- **What goes is what you were told.** That is everything in the folder of that space,
  also what they put there with another program, and nothing outside of it. If Spareshelf
  said that nothing is in it, and something came into it meanwhile, nothing is deleted.
- **It has to be their space.** Spareshelf knows it by the note in it, and by what tells
  their backups from any others. If you use the place for something else, or gave it to
  somebody else from another PC, Spareshelf says so and leaves it alone. Once a space is
  taken back, it never looks into that place again.
- **If a backup of theirs is running**, their Spareshelf notices within about two
  minutes, stops it, and says why. Yours waits for that before it deletes the last of
  it, for two and a half minutes at most.
- **Their Spareshelf tells them** that you took it back, which folders are no longer
  backed up, and what was archived there and is lost. It goes on saying so until they
  take that storage out of their settings. A folder that was only there is switched off,
  because nothing of it is left to back up.
- **Nothing is deleted on their PC.** Right before archiving takes files off it, their
  Spareshelf asks the space once more, and tries whether the backups in it still open. If
  it is stopped or taken back by then, or doesn't answer, the files stay.
- **Something is left for you to do.** In the folder a small note stays, which is what
  their Spareshelf reads. Once they know, delete the login where you made it, and then
  the folder. Until then that login still works. If you delete the login first, their
  Spareshelf only sees that it can't sign in.
- **Deleted isn't always gone.** A NAS or a server with a recycle bin puts what Spareshelf
  deletes in there, and a bucket can keep older versions. It takes up room until somebody
  empties the bin or deletes the bucket. Spareshelf looks for that at the end, and says so.
- **You can give the same place again**, to them or to somebody else. Somebody else needs
  a login of their own for it, because the old one would still open it. The note then
  names another space, and a Spareshelf that still has the old one goes by that: it says
  that the old one was taken back, and has it removed before it adds the new one.
- **If you delete it all by hand instead**, the note goes with the rest. Their Spareshelf
  then says that nothing is there any more, also when it happens in the middle of a
  backup, which restic alone would have called a success.
- **If your PC goes off in between**, Home says that it did not get to the end, and the
  page how far it got. Then you take the space back again. As long as nothing is
  deleted you can also let them keep it.
- **If you have Spareshelf on two PCs** and took it back from the other one, this one says
  so. It doesn't open the space again by accident, when you change its size for example.

## What is tested before an invitation is made

Spareshelf signs in the way they will, with that login and nothing else that your PC
knows, and looks around:

- Their folder has to be empty. If anything of yours or anybody else's can be
  seen from there, there is no invitation, and Spareshelf says what to change. The
  one exception is hidden files in the folder where the login begins. As a rule they
  belong to the login itself, so Spareshelf names them, and leaves it to you to see
  that none of them is yours.
- It goes up from that folder, looks into older states of it (snapshots), and
  looks for your backups by their address. Finding them stops it too.
- On a server it tries whether that login can run programs, or have its
  connections passed on into your network.
- With a bucket it tries whether the key opens any other: those that the key is
  told the names of, and those that your backups are in, also at the provider's
  other addresses. It looks for older versions of deleted files as well.
- It compares with the other spaces on your list. A login or a folder that somebody has
  already is not taken for anybody else, also when a second login leads to the same
  folder.
- It asks from the other side too, with the logins that you gave to others, because the
  new login doesn't show everything:
  - A key from before may open every bucket you make later.
  - If Ann has the folder `friends`, and Ben gets `friends/ben`, Ann could delete what is
    in there.
  - Where your PC doesn't have one of those logins any more, Spareshelf says what it could
    not find out, and goes on.
  - A server or NAS that goes by two names is two to Spareshelf. So type the same address
    for everybody who gets space there.
- It writes a file, reads it back and deletes it. Then it looks whether that is really
  gone, or in a recycle bin or kept as an older version. Old backups that their Spareshelf
  deletes would stay there as well, and it says how to switch that off.
- It asks how much room that login has. Less than what you are giving is said.

What it could not find out, it says. Where that could mean that the login opens
your backups or somebody else's, there is no invitation until it is known.

When you add storage of your own later, Spareshelf tries the keys that you gave to others
there too, and warns you if one opens it.

This is not a formality. On some storage a login that looks separate is not: the
manual of TrueNAS says that its SFTP does not lock people into their folder.

**On a NAS, Spareshelf can test less.** Windows signs in to a NAS as one person at a
time, so it looks at the folder with *your* login: that it is empty, that it is really in
that shared folder and no link to some other place, that none of your backups are in that
shared folder, that it is not inside the shared folder of somebody else on your list, that
it can be written to, and whether what is deleted goes to a recycle bin. Whether their
login opens anything else is for you to try once, and Spareshelf says so.

## Storage by storage

| Storage | A login of their own | Who keeps the size limit | An undo for deleted backups |
|---|---|---|---|
| **Hetzner Storage Box** | Yes, a "sub-account". It reaches its own folder only; the box's main login reaches all of them. Up to 100 per box. | Spareshelf. Hetzner has no limit per sub-account, only a switch that stops it from storing any more. | Snapshots of the box. They count towards its space. |
| **A Linux server** | Yes, a user locked into one folder (`ChrootDirectory` with `internal-sftp`). Spareshelf shows the commands. | The server, with a disk quota. Otherwise Spareshelf. | Only if the server makes snapshots. |
| **A NAS** | Yes, a user with one shared folder. Better not over SFTP: TrueNAS does not lock people in, and QNAP's manual lets only administrators in that way. | The NAS: Synology and TrueNAS have limits per user, and so has QNAP's QuTS hero. | Snapshots, where the NAS has them. |
| **S3** (Backblaze, Amazon, Wasabi, Cloudflare, Hetzner) | Yes, a bucket of their own and a key for that bucket. Hetzner's keys open every bucket of a project, so there it takes a bucket policy or a project of its own. At Wasabi the key also shows the names of your other buckets. | Spareshelf. None of them was found to keep a limit per bucket or key. | Older versions of the files, where the provider keeps them. |
| **A USB drive, or a folder on this PC** | No. A drive has no logins: whoever holds it can delete everything on it. | – | – |

### When it is a drive

Spareshelf explains why there is no invitation, and names what does work. It does
not set any of it up yet *(step 4)*:

- **They use this PC too, with a Windows account of their own.** Spareshelf makes a
  folder on the drive that only their account and administrators can open.
  Windows can keep a size limit per account, for the whole drive and not for one
  folder; switching that on takes an administrator.
- **They have a PC in the same home.** Share a folder with one account. Spareshelf
  shows the steps, and tests it like a NAS.
- **They live elsewhere.** Two honest ways: storage that is made for it (a NAS
  with a VPN, or a rented box), or a USB drive of *theirs* that is kept at your
  place. Spareshelf encrypts it, so you cannot read it, and it gives them a copy
  away from home with no server at all.

### When they are outside your home

A NAS or PC at home should not be opened to the internet for this. Spareshelf says
so, and points to a VPN instead. With that it works like at home.

## The size limit

- Before a backup, Spareshelf works out how much it adds. If that is more than what
  is left, nothing is sent, and it says how much is missing. What is stored
  already stays.
- Everything that lies in their folder counts, also what a backup left behind that
  was cut off. A space that had no room for a backup is cleaned up by the next day
  instead of once a month, though never in its first week.
- A large backup can take many evenings, with the PC off in between. The next try
  goes on with what has arrived, except that it sends the last ten minutes of it
  again: restic writes down what has arrived only that often, and what it has not
  written down it doesn't know of. A cleanup would throw away what has arrived so
  far, so it waits, though never for longer than three of its usual rounds.
- What was just on its way when a backup is cut off stays on the storage half sent:
  up to six files of about 9 MB in a trial. restic never looks at them again.
  Spareshelf clears them away before the next backup, once they are a day old. On
  storage of your own the regular cleanup does it.
- What a cleanup deletes has to be gone. A recycle bin on a NAS or server, or a bucket
  that keeps older versions, holds on to every old backup, and to Spareshelf that is no
  part of their space. So switch it off for their folder. **Spaces you gave** says how
  much is in a recycle bin.
- Where the storage keeps a limit as well, that one holds whatever anybody does.
  Set it 10 GiB above the size you give, and Spareshelf names the number. Before a
  cleanup takes away a file that is only partly needed, it stores the rest of it
  again, and a space that is full to the last byte has no room for that. When it
  comes to that all the same, Spareshelf cleans up without storing anything again,
  which frees less.
- Where it does not, somebody who goes around Spareshelf could store more. You see
  how much each person uses, are told when someone is over, and can take the space
  back. Stopping it counts for their Spareshelf only. Whoever goes around that has to be
  stopped where you made the login.

## What it costs you

- **Room.** Nothing is shared between people. A file that you both have takes up
  its room twice, because each of you has a password of your own.
- **Time.** Working out how much a backup adds takes less time than the backup,
  because nothing is sent. While the whole folder would fit into what is left, it
  is skipped.
- **Money.** On S3, what they store and download is on your bill.

## What could go wrong

| What could happen | What Spareshelf does | What is left |
|---|---|---|
| Somebody who controls the storage wants to read their files | Their password is made on their PC, is never in the invitation, and never reaches you. It is always one made by Spareshelf, too long to guess. | You see sizes and times, and the address they connect from. On a NAS you can also see which PC and which account that is. restic by itself writes the PC's name and the Windows user name where the storage's owner can read them; Spareshelf puts neutral ones there instead. |
| They, or somebody with their login, want your backups | A login of their own, tested first. Yours have a password of their own besides. | – |
| Two people you gave space to get at each other's | A login or a folder is only ever for one of them. That is tested before each invitation, from both sides. | Spareshelf knows the spaces on your list, as they were on that day. It doesn't notice what you change at the storage later. |
| Somebody else gets the invitation | It is sealed with the code, and Spareshelf does not take it any more after a week. | With the file *and* the code they could fill or empty that space, but read nothing. Take it back and make a new one. |
| A stranger sends an invitation | Spareshelf shows whose it is and where it leads before it connects: the server on a line of its own, so that nothing else can be made to look like it. It takes nothing from the file but an address, a login and a size, in plain characters. No settings, and no commands. | Accept one only from somebody you know. |
| The owner puts other backups in place of theirs, and tells them a new password for these | Spareshelf knows the backups it made, and doesn't take a password that opens others. Where it finds backups before it has made any, it says that whoever knows their password can read what is added. | – |
| The storage has lost something, and nobody has noticed yet | Before archiving deletes anything here, Spareshelf has the storage checked for everything that was archived. If a part is missing, nothing is deleted. Once anything is found to be missing or damaged, a notification says so, and Home does until a check finds all of it in order. Restoring brings back everything else, and names what is missing. | That finds files that are gone or cut short. What changed inside a file is found by the weekly check, which reads back another eighth of everything each time, and so all of it within two months. |
| A virus on their PC deletes their backups | It cannot reach yours. Where the storage can, their login may only add, and deleting needs a key kept on a USB stick *(step 5)*. | Without that, or snapshots, they are gone. |
| Somebody gets at your PC | The logins of the spaces you gave are on it, encrypted for your Windows account, like your own. | Whoever can use your account can delete what is in those spaces, as they can delete your own backups. They can't read any of it. |
| You take the space back by mistake, stop paying, or the disk breaks | Spareshelf has told them from the start to keep another copy. Before it takes a space back, it says what is in it and has you type the name. | Nobody can bring it back. |
| They lose the PC and the password | The recovery sheet has to be saved before the first backup. | Without it the backups are lost, and nobody can help. |
| They keep something there that they shouldn't | You cannot see it, and Spareshelf says so before you invite anyone. | It is your storage, in your name. Only for people you trust. |

## Never the only copy

The rule that governments and backup companies agree on is **3-2-1**: three copies
of whatever you cannot replace (the one you use, and two backups), on two
different devices, one of them somewhere else. Britain's NCSC adds that one of
them should not be connected all the time, so that a virus cannot reach it. Most
of them say to try getting files back now and then.

What Spareshelf does about it:

- **Before anything goes into someone else's space**, and wherever such storage is
  chosen: "Don't keep the only copy of anything important there. The storage can
  break, and its owner can delete it."
- **Before archiving**, which takes files off the PC: that the archive is then the
  only copy there is, and to keep another of anything that cannot be replaced. In
  someone else's space it says whose it is, too.
- **A folder can go to more than one storage.** You tick them for a whole category in
  Settings, or for one folder with "Edit" in Folders. Each storage gets a
  backup of its own, made from the folder itself, so a fault in one is not passed on to
  the other. While one is unplugged or switched off, the others get theirs all the
  same, and it gets its own once it is back.
- **Home counts the copies** and says where they are: "On this PC, in “NAS”, and away
  from home in “Box”." Where one is missing, it names the one thing that helps most:
  storage of yours that has room for it, or another kind to add.
- **Archiving waits for every storage of the folder.** Nothing is deleted from your PC
  before each of them has all of it. If one can't be reached, the files stay, and
  Spareshelf says which one it is. To bring the folder back, one that has all of it is
  enough, and Spareshelf takes the nearest. If something in that one turns out to be damaged,
  it comes from the next.
- **Before you delete a folder from one storage** that isn't on your PC any more, Spareshelf
  asks its other storage whether that still has it as it was last. You type the folder's
  name to confirm, as for any last copy, in these cases:
  - The other storage can't be asked, or doesn't have it.
  - The folder was cleared out before the other storage got it, so most of its files are in
    this one only.

  If the folder is archived while that question is open, nothing is deleted, and you are
  told why.

### What counts as a copy

The folder on your PC is one. A backup is one more if it is whole, not older than the
folder's schedule allows, and on another device. These are none:

- a backup on the device that the folder itself is on, or a second one on the device of
  the first. One fault takes both. If that is all that a folder has, Home says that it is
  backed up, "but on the same device"
- a backup that lacks a whole part of the folder, because that wasn't there when it was made
- whatever is in storage that turned out to be damaged, in a check or while something was
  restored, until a check finds that part of it in order again
- the folder itself, while it isn't on your PC: its drive is somewhere else, say, or
  somebody deleted it.

Three things count all the same, because calling them no copy would be a false alarm:

- a backup that is late only because its drive isn't plugged in. It counts for 30 days,
  as long as another backup of the folder is as it should be. A drive in a drawer is a good
  copy, and nobody should have to plug it in every day
- a backup of a folder that isn't on your PC now, however old it is. Nothing in the folder
  can have changed since
- a backup that left out single files, because another program had them open, say. Home says
  how many, and the next backup tries them again.

Whether storage is away from home, Spareshelf tells by its address, without asking anything
on the network. Where that doesn't show, it counts as at home, because one copy too few
on that page does less harm than one that burns along with the rest. You can say where it
really is: "Where it is kept" in Settings.

It has its limits:

- An archived folder gets no second copy when you add storage later. Nothing of it is on
  your PC that could be sent there, so you have to bring it back first. Home says so.
- That two storages are on one external disk, Spareshelf only sees while it is plugged in.
- A server or NAS that goes by two names counts as two devices.

## What cannot be promised

- That a space is safe from whoever owns the storage. They can always delete it.
- That the size limit holds on storage that keeps none itself.
- That a login is shut in on storage that nobody has tried. That is what the test
  before the invitation is for.

## In which order

1. Invitation, test, limit and warnings, for Hetzner, servers, NAS and S3. **Built.**
2. The owner's page: who uses how much, when their last backup was, change the
   size, stop it, take it back. **Built.**
3. A folder in two storages, and Home counting the copies. **Built.**
4. Drives: Windows accounts on this PC, and a drive kept at someone's place.
5. Logins that can only add, where the storage can do that.
6. A login at Hetzner that Spareshelf makes itself. That takes a key from Hetzner,
   and such a key could also delete the whole box. So it is an extra, Spareshelf
   asks for the key each time, and it never keeps it. Until then you make the login
   at Hetzner by hand, with the steps Spareshelf shows.

## Tried for real

- **The first step**, inviting somebody, on one PC with test servers and on a real Hetzner
  Storage Box, with a sub-account made for that. The login saw its own folder and nothing
  else.
- **The second step**, the page for what you gave, on one PC only: copies of Spareshelf for
  the owner and for two friends, and a test server between them.
- **The third step**, a folder in two storages, on one PC only, with two test servers that
  were slowed down, cut off and damaged.

A server of one's own, S3 at a real provider and a NAS are still to be tried, and the
second and third step on a real Storage Box.

## Read for this

- Backup rules: [US-CERT, Data Backup Options](https://www.cisa.gov/sites/default/files/publications/data_backup_options.pdf),
  [NCSC, Offline backups in an online world](https://www.ncsc.gov.uk/blog-post/offline-backups-in-an-online-world),
  [NCSC, for families](https://www.ncsc.gov.uk/collection/top-tips-for-staying-secure-online/always-back-up-your-most-important-data),
  [CISA, ransomware guide](https://www.cisa.gov/stopransomware/ransomware-guide),
  [Backblaze](https://www.backblaze.com/blog/the-3-2-1-backup-strategy/),
  [Veeam](https://www.veeam.com/blog/321-backup-rule.html)
- restic: [threat model](https://restic.readthedocs.io/en/stable/100_references.html#threat-model),
  [add-only storage](https://restic.readthedocs.io/en/stable/060_forget.html#security-considerations-in-append-only-mode),
  [interrupted backups](https://restic.readthedocs.io/en/stable/faq.html)
- Hetzner Storage Box: [overview](https://docs.hetzner.com/storage/storage-box/general),
  [SSH](https://docs.hetzner.com/storage/storage-box/access/access-ssh-rsync-borg),
  [snapshots](https://docs.hetzner.com/storage/storage-box/snapshots)
- Servers and NAS: [OpenSSH](https://man.openbsd.org/sshd_config),
  [Synology](https://kb.synology.com/en-af/DSM/help/DSM/AdminCenter/file_user_create?version=7),
  [TrueNAS limits](https://www.truenas.com/docs/scale/25.10/scaletutorials/datasets/managequotas/),
  [TrueNAS SFTP](https://www.truenas.com/docs/scale/25.10/scaletutorials/systemsettings/services/sshservicescale/),
  [QNAP SFTP](https://docs.qnap.com/operating-system/qts/5.0.x/en-us/configuring-ssh-connections-928DF42B.html),
  [QNAP limits](https://docs.qnap.com/operating-system/quts-hero/5.1.x/en-us/creating-a-local-user-EFDA0736.html)
- S3: [Backblaze keys](https://www.backblaze.com/docs/cloud-storage-application-keys),
  [Amazon policies](https://docs.aws.amazon.com/AmazonS3/latest/userguide/example-policies-s3.html),
  [Wasabi](https://docs.wasabi.com/docs/how-do-i-set-up-wasabi-for-user-access-separation),
  [Cloudflare](https://developers.cloudflare.com/r2/api/tokens/),
  [Hetzner](https://docs.hetzner.com/storage/object-storage/faq/s3-credentials/)
- S3, one key at several addresses: [Hetzner](https://docs.hetzner.com/storage/object-storage/overview),
  [Cloudflare](https://developers.cloudflare.com/r2/reference/data-location/),
  [Amazon](https://docs.aws.amazon.com/AmazonS3/latest/API/API_ListBuckets.html).
  Older versions: [Backblaze](https://www.backblaze.com/docs/cloud-storage-s3-compatible-api-bucket-versions)
- Windows: [size limits per account](https://learn.microsoft.com/en-us/windows-server/administration/windows-commands/fsutil-quota),
  [sharing a folder](https://support.microsoft.com/en-us/windows/file-sharing-over-a-network-in-windows-b58704b2-f53a-4b82-7bc1-80f9994725bf)
