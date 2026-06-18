# approval-workflow-store

This is a prototype of a *pure* approval workflow based secret store.

Typically, an approval workflow is a method of adding security to a secret
store that returns a wrapped token instead of the actual secret. The
requester then waits for an approval by some kind of admin user, after which
point they may request their secrets.

In this prototype, we don't use any authentication, and rely purely on the
approval.

# Use-Case

_Pedantically speaking, **none**, because this is a prototype! Don't use it for
anything important! Definitely don't expose it to the internet!_

But this is *designed* to solve a lightweight bootstrapping problem in a
homelab. For example:
* The of SSH keys a new VM's default user should accept
* DB credentials for an internal app
* API keys
* Maybe even short-lived TLS private keys + certs?

Especially information early on in setting up a new host.

## Differences From Most Approval Workflows

The distinction vs existing approval workflows is that we aren't actually
authenticating *and* waiting on an approval. We are allowing anonymous usage
(presumably from inside your LAN). And we expect approvals will come quickly --
quickly enough that we just hang the HTTP request until an approval or denial
comes.

# Alternatives

## Existing Secret Stores

Why not just use one of the many excellent secret stores that already exist?
It's generally a paid feature.

* Vault uses [Control
  Groups](https://developer.hashicorp.com/vault/docs/enterprise/control-groups)
  to accomplish this, but it's a paid feature.
* OpenBao has [an open RFC for approval
  workflows](https://openbao.org/community/rfcs/control-groups/) which seems to be under active
  development, but is not done as of this writing.
* Infisical uses [Approval
  Workflows](https://infisical.com/docs/documentation/platform/pr-workflows),
  which are also a paid feature.

## Just `scp` it over!

This is what I do today! The advantage over just `scp`-ing the data over is
that you can write one script to do setup. And in a sufficiently dynamic
environment, you might not know your new VM's IP or hostname yet.

# Setup/Usage

Build it:
```
go build
```

Run it (and maybe bind to 0.0.0.0 if you want to allow external requests):
```
./approval-workflow-store [--addr 0.0.0.0:8200]
```

Put something in the data directory:
```
echo "my special data" > data/foo
```

Request the data, and wait (up to 15 minutes in this example):
```
curl -s --max-time 900 -H X-Hostname:$(hostname -f) -H X-Comment:my-metadata localhost:8200/request/foo | jq .
```

Watch the logs for the request UUID, then in another terminal, approve it:
```
curl -s -H X-Comment:approval-comment localhost:8200/approve/<UUID>
```

Back in your request window, you should see something like this:
```
{
  "data": "my special data\n",
  "id": "foo"
}
```

# TODO

This is hugely incomplete! I still need to implement:
* Notification (right now you have to watch the logs). Probably
  webhook-based.
* Web UI for approval. Webhook should send a link to approve or deny.
    * How to handle auth here? Can it be linked to the notification? (Just send
      a special URL with a key.)
* Implement denials. (Right now it's fine, you just let the request hang, but
  it would be nice to permanently close it.)
* Figure out if we'll ever use the UUID-based log files we keep in `requests/`.
* Probably a more complex flow -- rather than one-shot requests, probably
  request a role by name, get a token back, use it to request as much as you
  need before the TTL expires.
    *  This will require some kind of role/ACL setup. Must stay lightweight.
