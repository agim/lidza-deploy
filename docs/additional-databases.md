# Adding a database to an application

An application gets its first PostgreSQL database when it is created
(`DATABASE_URL`). **Databases → New database** adds another one to an
existing application:

1. Choose the application.
2. Name the environment variable that receives the new database's URL. It
   is written in capitals and ends in `_DATABASE_URL`, for example
   `QUEUE_DATABASE_URL`.

The application's server creates the database, writes the variable into the
application's environment and restarts the application (a container
application is redeployed). The URL never passes through the control panel.

- A variable that already has a value is not replaced; choose another name
  or delete the variable first.
- The new variable is managed with its database: it cannot be edited in
  Environment.
- The database appears on the Databases page with its own backup schedule
  (a native application's follows its first database's schedule; a container
  application's starts daily), is backed up before deployments, and is
  archived, retained and removed with the application like its first one.
- A native application's additional database is named after the application
  and the variable (`app_shop_queue`) and lives in the same PostgreSQL
  cluster as its first one.
- Applications adopted from an existing host configuration keep their own
  databases; a database cannot be added to them here.
- An application created here that has additional databases cannot be moved
  to another server yet; the move plan says so.

What the application does with the database (which tables, which adapter)
is the application's own configuration.
