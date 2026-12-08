# gc line invite

Mint a 6-digit invite code that binds one LINE user as an owner.

## Usage

```
gc line invite
```

Anyone on LINE who learns an official account's id can add it and write to
it, so the account's friends are not the city's owners. An owner is a LINE
user who sent a live invite code in their one-to-one chat with the account.

- A code is valid for 24 hours and is spent by its first use.
- Digits typed full-width (０１２…) and with spaces count.
- Until a person is bound, nothing they write reaches the mayor: they get
  one fixed line a day that asks for the code.
- A group needs no code: it is admitted when a bound owner writes in it.

The verb prints the code and the two lines to tell the person, in English
and in Japanese. Hand each person their own code.
