package app

// Admins are the framework's admin package's (DdAdmin, its Admins page):
// the owners are the logins the server's configuration names (admins),
// always admins, of level 0; the others are kept in the app's own data, so a
// change holds on every node at once. A lower level is more authority; a
// page of the admin area that names a level is for admins whose own level is
// lower than it, and the admin area's navigation is the admin package's
// menu (menu: admin).
