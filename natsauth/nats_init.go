package natsauth

import (
	"context"
	"database/sql"
	"fmt"
	"log/slog"

	"ganigeorgiev.com/pocketbase/dbx"
	"ganigeorgiev.com/pocketbase/pocketbase/core"
	"ganigeorgiev.com/pocketbase/pocketbase/tools/types"
)

func (m *NATSAuthModule) initNATSAuthCollections(app core.App) error {

	apiRule := "@request.auth.id != ''"
	if m.cfg.APIToken != "" {
		apiRule = fmt.Sprintf("@request.headers.x_token = '%s' || @request.auth.id != ''", m.cfg.APIToken)
	}

	operatorCollection, err := initNATSAuthOperatorsCollection(m.ctx,
		app,
		m.logger,
		apiRule,
		m.cfg.TeamsCollection,
		m.cfg.InitialOperatorURLs)
	if err != nil {
		return err
	}

	limitCollection, err := initNATSAuthLimitsCollection(m.ctx,
		app,
		m.logger,
		apiRule,
		operatorCollection)
	if err != nil {
		return err
	}
	accountCollection, err := initNATSAuthAccountsCollection(m.ctx,
		app,
		m.logger,
		apiRule,
		m.cfg.TeamsCollection,
		operatorCollection,
		limitCollection,
		m.cfg.InitialOperatorURLs,
		m.cfg.InitialAccountName,
		m.cfg.InitialAccountPublicKey,
		m.cfg.InitialAccountSigningSeed)
	if err != nil {
		return err
	}

	_, err = initNATSAuthK8sAccessCollection(m.ctx,
		app,
		m.logger,
		apiRule,
		accountCollection)
	if err != nil {
		return err
	}

	// create pending collection
	pendingCollection, err := initNATSAuthAccountsPendingCollection(m.ctx,
		app,
		m.logger,
		apiRule,
		accountCollection)
	if err != nil {
		return err
	}

	// create signing keys collection
	signingKeysCollection, err := initNATSAuthSigningKeysCollection(m.ctx,
		app,
		m.logger,
		apiRule,
		accountCollection)
	if err != nil {
		return err
	}

	userCollection, err := initNATSAuthUsersCollection(m.ctx,
		app,
		m.logger,
		apiRule,
		accountCollection,
		signingKeysCollection)
	if err != nil {
		return err
	}

	// create api tokens collection
	apiTokensCollection, err := initNATSAuthAPITokensCollection(m.ctx,
		app,
		m.logger,
		accountCollection)
	if err != nil {
		return err
	}

	m.NATSOperatorCollection = operatorCollection
	m.NATSAccountCollection = accountCollection
	m.NATSAccountPendingCollection = pendingCollection
	m.NATSUserCollection = userCollection
	m.NATSLimitsCollection = limitCollection
	m.NATSSigningKeysCollection = signingKeysCollection
	m.NATSAPITokensCollection = apiTokensCollection

	return nil
}

func initNATSAuthOperatorsCollection(ctx context.Context, app core.App,
	logger *slog.Logger,
	rule string,
	teamsCollection *core.Collection,
	initialOperatorURLs string) (*core.Collection, error) {

	collection, err := app.FindCollectionByNameOrId("nats_auth_operators")

	if err == sql.ErrNoRows {
		collection = core.NewBaseCollection("nats_auth_operators")
	}
	if err != nil && err != sql.ErrNoRows {
		return nil, err
	}

	var teamsRule string
	if teamsCollection != nil {
		teamsRule = " && (teams:length = 0 || teams.members.id ?= @request.auth.id)"
	}

	collection.ListRule = types.Pointer(rule + teamsRule)
	collection.ViewRule = types.Pointer(rule + teamsRule)
	collection.CreateRule = types.Pointer(rule + teamsRule)
	collection.UpdateRule = types.Pointer(rule + teamsRule)
	collection.DeleteRule = types.Pointer(rule + teamsRule)
	collection.Indexes = types.JSONArray[string]{
		"create unique index nats_operators_unique_url on keys (url)",
		"create unique index nats_operators_unique_public_key on keys (public_key)",
	}
	addOrUpdateField(collection, &core.TextField{
		Name:        "url",
		Required:    true,
		Presentable: true,
	})
	addOrUpdateField(collection, &core.TextField{
		Name:     "description",
		Required: false,
	})
	addOrUpdateField(collection, &core.TextField{
		Name:     "public_key",
		Required: false,
	})
	addOrUpdateField(collection, &core.TextField{
		Name:     "private_key",
		Required: false,
	})
	addOrUpdateField(collection, &core.TextField{
		Name:     "seed",
		Required: false,
	})
	addOrUpdateField(collection, &core.TextField{
		Name:     "jwt",
		Required: false,
	})
	addOrUpdateField(collection, &core.TextField{
		Name:     "sign_public_key",
		Required: false,
	})
	addOrUpdateField(collection, &core.TextField{
		Name:     "sign_private_key",
		Required: false,
	})
	addOrUpdateField(collection, &core.TextField{
		Name:     "sign_seed",
		Required: false,
	})
	addOrUpdateField(collection, &core.TextField{
		Name:     "sign_seed",
		Required: false,
	})
	// If not teams are assigned everybody can access this operator / installation
	// If one or more teams are assigned, then only the assigned teams can access this operator / installation
	if teamsCollection != nil {
		addOrUpdateField(collection, &core.RelationField{
			Name:         "teams",
			CollectionId: teamsCollection.Id,
			MaxSelect:    10000,
			MinSelect:    0,
		})
	}

	// validate and submit (internally it calls app.SaveCollection(collection) in a transaction)
	if err := app.Save(collection); err != nil {
		return nil, err
	}

	if initialOperatorURLs != "" {
		rec, err := app.FindAllRecords("nats_auth_operators", dbx.HashExp{
			"url": initialOperatorURLs,
		})
		if err != nil {
			return nil, err
		}

		if len(rec) == 0 {
			logger.InfoContext(ctx, "Creating initial operator...")
			// creating initial operator
			record := core.NewRecord(collection)
			record.Set("url", initialOperatorURLs)
			err = app.Save(record)
			if err != nil {
				return nil, err
			}
		} else {
			logger.InfoContext(ctx, "Initial operator already exists")
		}
	}

	return collection, nil
}

func initNATSAuthAccountsCollection(ctx context.Context,
	app core.App,
	logger *slog.Logger,
	rule string,
	teamsCollection *core.Collection,
	operatorCollection *core.Collection,
	limitCollection *core.Collection,
	initialOperatorURLs string,
	InitialAccountName string,
	InitialAccountPublicKey string,
	InitialAccountSigningSeed string) (*core.Collection, error) {

	collection, err := app.FindCollectionByNameOrId("nats_auth_accounts")

	if err == sql.ErrNoRows {
		collection = core.NewBaseCollection("nats_auth_accounts")
	}
	if err != nil && err != sql.ErrNoRows {
		return nil, err
	}

	var teamsRule string
	if teamsCollection != nil {
		teamsRule = " && (teams:length = 0 || teams.members.id ?= @request.auth.id)"
	}

	collection.ListRule = types.Pointer(rule + teamsRule + " && name != 'SYS'")
	collection.ViewRule = types.Pointer(rule + teamsRule + " && name != 'SYS'")
	collection.CreateRule = types.Pointer(rule + teamsRule + " && name != 'SYS'")
	collection.UpdateRule = types.Pointer(rule + teamsRule + " && name != 'SYS'")
	collection.DeleteRule = types.Pointer(rule + teamsRule + " && name != 'SYS'")
	collection.Indexes = types.JSONArray[string]{
		"create unique index nats_accounts_unique_name_operator on keys (name,operator)",
		"create unique index nats_accounts_unique_public_key on keys (public_key)",
	}

	addOrUpdateField(collection, &core.TextField{
		Name:     "name",
		Required: true,
	})
	addOrUpdateField(collection, &core.TextField{
		Name: "description",
	})
	addOrUpdateField(collection, &core.RelationField{
		Name:          "operator",
		Required:      true,
		CollectionId:  operatorCollection.Id,
		MaxSelect:     1,
		CascadeDelete: true,
	})
	addOrUpdateField(collection, &core.TextField{
		Name:     "public_key",
		Required: false,
	})
	addOrUpdateField(collection, &core.TextField{
		Name:     "private_key",
		Required: false,
	})
	addOrUpdateField(collection, &core.TextField{
		Name:     "seed",
		Required: false,
	})
	addOrUpdateField(collection, &core.TextField{
		Name:     "jwt",
		Required: false,
	})
	addOrUpdateField(collection, &core.TextField{
		Name:     "sign_public_key",
		Required: false,
	})
	addOrUpdateField(collection, &core.TextField{
		Name:     "sign_private_key",
		Required: false,
	})
	addOrUpdateField(collection, &core.TextField{
		Name:     "sign_seed",
		Required: false,
	})
	addOrUpdateField(collection, &core.RelationField{
		Name:         "limits",
		CollectionId: limitCollection.Id,
		Required:     false,
		MaxSelect:    1,
	})
	// If not teams are assigned everybody can access this account
	// If one or more teams are assigned, then only the assigned teams can access this account
	if teamsCollection != nil {
		addOrUpdateField(collection, &core.RelationField{
			Name:         "teams",
			CollectionId: teamsCollection.Id,
			MaxSelect:    10000,
			MinSelect:    0,
		})
	}

	// validate and submit (internally it calls app.SaveCollection(collection) in a transaction)
	if err := app.Save(collection); err != nil {
		return nil, err
	}
	if initialOperatorURLs != "" {
		if InitialAccountName == "" || InitialAccountPublicKey == "" || InitialAccountSigningSeed == "" {
			return nil, fmt.Errorf("InitialAccountName, InitialAccountPublicKey and InitialAccountSigningSeed must be set")
		}
		logger.InfoContext(ctx, "Making sure initial account exists...")

		var operatorID string
		// 1. lets find Operator ID
		operatorRecords, err := app.FindAllRecords("nats_auth_operators",
			dbx.HashExp{
				"url": initialOperatorURLs,
			})
		if err != nil {
			logger.ErrorContext(ctx, "Could not find initial operator(error)", slog.String("error", err.Error()))
			return nil, err
		}
		if len(operatorRecords) == 0 {
			return nil, fmt.Errorf("Could not find initial operator")
		} else {
			operatorID = operatorRecords[0].Id
		}
		// 2. check if account exists
		initAccountRecords, err := app.FindAllRecords("nats_auth_accounts",
			dbx.HashExp{
				"operator": operatorID,
				"name":     InitialAccountName,
			})
		if err != nil {
			logger.ErrorContext(ctx, "Could not find initial account(error)", slog.String("error", err.Error()))
			return nil, err
		}
		if len(initAccountRecords) == 0 {
			// does not exist yet => create
			logger.InfoContext(ctx, "Creating initial account...")
			record := core.NewRecord(collection)
			record.Set("operator", operatorID)
			record.Set("name", InitialAccountName)
			record.Set("public_key", InitialAccountPublicKey)
			record.Set("sign_seed", InitialAccountSigningSeed)
			err = app.Save(record)
			if err != nil {
				return nil, err
			}
		} else {
			logger.InfoContext(ctx, "Initial account already exists")
		}
	}
	return collection, nil
}

func initNATSAuthAccountsPendingCollection(ctx context.Context,
	app core.App,
	logger *slog.Logger,
	rule string,
	accountCollection *core.Collection) (*core.Collection, error) {

	collection, err := app.FindCollectionByNameOrId("nats_auth_accounts_pending")

	if err == sql.ErrNoRows {
		collection = core.NewBaseCollection("nats_auth_accounts_pending")
	}
	if err != nil && err != sql.ErrNoRows {
		return nil, err
	}

	// the account relation only has a `teams` field when teams are enabled,
	// so only reference it in the rules in that case
	accountTeamsRule := ""
	if accountCollection.Fields.GetByName("teams") != nil {
		accountTeamsRule = " && (account.teams:length = 0 || account.teams.members.id ?= @request.auth.id)"
	}

	collection.ListRule = types.Pointer(rule + accountTeamsRule)
	collection.ViewRule = types.Pointer(rule + accountTeamsRule)
	collection.CreateRule = nil
	collection.UpdateRule = nil
	collection.DeleteRule = nil
	collection.Indexes = types.JSONArray[string]{
		"create unique index nats_auth_accounts_pending_unique on keys (account)",
	}

	addOrUpdateField(collection, &core.RelationField{
		Name:          "account",
		Required:      true,
		CollectionId:  accountCollection.Id,
		MaxSelect:     1,
		CascadeDelete: true,
	})

	addOrUpdateField(collection, &core.SelectField{
		Name:      "action",
		Required:  true,
		MaxSelect: 1,
		Values:    []string{"upsert", "delete"},
	})

	addOrUpdateField(collection, &core.TextField{
		Name: "message",
	})
	if err := app.Save(collection); err != nil {
		return nil, err
	}
	return collection, nil
}

func initNATSAuthSigningKeysCollection(_ context.Context,
	app core.App,
	_ *slog.Logger,
	rule string,
	accountCollection *core.Collection) (*core.Collection, error) {

	collection, err := app.FindCollectionByNameOrId("nats_auth_signing_keys")

	if err == sql.ErrNoRows {
		collection = core.NewBaseCollection("nats_auth_signing_keys")
	}
	if err != nil && err != sql.ErrNoRows {
		return nil, err
	}

	collection.ListRule = types.Pointer(rule)
	collection.ViewRule = types.Pointer(rule)
	collection.CreateRule = types.Pointer(rule)
	collection.UpdateRule = types.Pointer(rule)
	collection.DeleteRule = types.Pointer(rule)
	collection.Indexes = types.JSONArray[string]{
		"create unique index nats_signing_keys_unique_role_account on keys (role,account)",
		"create unique index nats_signing_keys_unique_public_key on keys (public_key)",
	}

	addOrUpdateField(collection, &core.TextField{
		Name:     "role",
		Required: true,
	})
	addOrUpdateField(collection, &core.RelationField{
		Name:          "account",
		Required:      true,
		CollectionId:  accountCollection.Id,
		MaxSelect:     1,
		CascadeDelete: true,
	})
	addOrUpdateField(collection, &core.JSONField{
		Name:     "publish",
		Required: false,
	})
	addOrUpdateField(collection, &core.JSONField{
		Name:     "subscribe",
		Required: false,
	})
	addOrUpdateField(collection, &core.TextField{
		Name:     "public_key",
		Required: false,
	})
	addOrUpdateField(collection, &core.TextField{
		Name:     "private_key",
		Required: false,
	})
	addOrUpdateField(collection, &core.TextField{
		Name:     "seed",
		Required: false,
	})

	// validate and submit (internally it calls app.SaveCollection(collection) in a transaction)
	if err := app.Save(collection); err != nil {
		return nil, err
	}
	return collection, nil
}

func initNATSAuthUsersCollection(_ context.Context,
	app core.App,
	_ *slog.Logger,
	rule string,
	accountCollection *core.Collection,
	signingKeysCollection *core.Collection) (*core.Collection, error) {

	collection, err := app.FindCollectionByNameOrId("nats_auth_users")

	if err == sql.ErrNoRows {
		collection = core.NewBaseCollection("nats_auth_users")
	}
	if err != nil && err != sql.ErrNoRows {
		return nil, err
	}

	collection.ListRule = types.Pointer(rule)
	collection.ViewRule = types.Pointer(rule)
	collection.CreateRule = types.Pointer(rule)
	collection.UpdateRule = types.Pointer(rule)
	collection.DeleteRule = types.Pointer(rule)
	collection.Indexes = types.JSONArray[string]{
		"create unique index nats_users_unique_name_account on keys (name,account)",
		"create unique index nats_users_unique_public_key on keys (public_key)",
	}

	addOrUpdateField(collection, &core.TextField{
		Name:     "name",
		Required: true,
	})
	addOrUpdateField(collection, &core.TextField{
		Name:     "description",
		Required: false,
	})
	addOrUpdateField(collection, &core.RelationField{
		Name:          "account",
		Required:      true,
		CollectionId:  accountCollection.Id,
		MaxSelect:     1,
		CascadeDelete: true,
	})
	addOrUpdateField(collection, &core.RelationField{
		Name:         "signing_key",
		Required:     false,
		CollectionId: signingKeysCollection.Id,
		MaxSelect:    1,
	})
	addOrUpdateField(collection, &core.BoolField{
		Name:     "bearer",
		Required: false,
	})
	addOrUpdateField(collection, &core.TextField{
		Name:     "public_key",
		Required: false,
	})
	addOrUpdateField(collection, &core.TextField{
		Name:     "private_key",
		Required: false,
	})
	addOrUpdateField(collection, &core.TextField{
		Name:     "seed",
		Required: false,
	})
	addOrUpdateField(collection, &core.TextField{
		Name:     "jwt",
		Required: false,
	})
	addOrUpdateField(collection, &core.TextField{
		Name:     "creds",
		Required: false,
	})

	// validate and submit (internally it calls app.SaveCollection(collection) in a transaction)
	if err := app.Save(collection); err != nil {
		return nil, err
	}
	return collection, nil
}

func initNATSAuthLimitsCollection(_ context.Context,
	app core.App,
	_ *slog.Logger,
	rule string,
	operatorCollection *core.Collection) (*core.Collection, error) {

	collection, err := app.FindCollectionByNameOrId("nats_auth_limits")

	if err == sql.ErrNoRows {
		collection = core.NewBaseCollection("nats_auth_limits")
	}
	if err != nil && err != sql.ErrNoRows {
		return nil, err
	}

	collection.ListRule = types.Pointer(rule)
	collection.ViewRule = types.Pointer(rule)
	collection.CreateRule = types.Pointer(rule)
	collection.UpdateRule = types.Pointer(rule)
	collection.DeleteRule = types.Pointer(rule)
	collection.Indexes = types.JSONArray[string]{
		"create unique index nats_auth_limits_unique_name_operator on nats_auth_limits (name,operator)",
	}

	addOrUpdateField(collection, &core.TextField{
		Name:     "name",
		Required: true,
	})
	addOrUpdateField(collection, &core.RelationField{
		Name:          "operator",
		Required:      true,
		CollectionId:  operatorCollection.Id,
		MaxSelect:     1,
		CascadeDelete: true,
	})
	addOrUpdateField(collection, &core.SelectField{
		Name:     "type",
		Required: true,
		Values: []string{
			"account",
		},
		MaxSelect: 1,
	})

	addOrUpdateField(collection, &core.NumberField{
		Name:     "max_connections",
		Required: true,
		OnlyInt:  true,
	})

	addOrUpdateField(collection, &core.NumberField{
		Name:    "jetstream_max_memory",
		OnlyInt: true,
	})

	addOrUpdateField(collection, &core.NumberField{
		Name:    "jetstream_max_disk",
		OnlyInt: true,
	})

	addOrUpdateField(collection, &core.BoolField{
		Name:     "default",
		Required: false,
	})

	// validate and submit (internally it calls app.SaveCollection(collection) in a transaction)
	if err := app.Save(collection); err != nil {
		return nil, err
	}
	return collection, nil
}

func initNATSAuthAPITokensCollection(_ context.Context,
	app core.App,
	_ *slog.Logger,
	accountCollection *core.Collection) (*core.Collection, error) {

	collection, err := app.FindCollectionByNameOrId(APITokensCollectionName)

	if err == sql.ErrNoRows {
		collection = core.NewBaseCollection(APITokensCollectionName)
	}
	if err != nil && err != sql.ErrNoRows {
		return nil, err
	}

	// API tokens are only manageable by superusers (admins).
	adminRule := "@request.auth.collectionName = '" + core.CollectionNameSuperusers + "'"

	collection.ListRule = types.Pointer(adminRule)
	collection.ViewRule = types.Pointer(adminRule)
	collection.CreateRule = types.Pointer(adminRule)
	collection.UpdateRule = types.Pointer(adminRule)
	collection.DeleteRule = types.Pointer(adminRule)
	collection.Indexes = types.JSONArray[string]{
		"create unique index nats_api_tokens_unique_name_account on keys (name,account)",
		"create unique index nats_api_tokens_unique_token on keys (token)",
	}

	addOrUpdateField(collection, &core.TextField{
		Name:        "name",
		Required:    true,
		Presentable: true,
	})
	addOrUpdateField(collection, &core.TextField{
		Name:     "description",
		Required: false,
	})
	addOrUpdateField(collection, &core.RelationField{
		Name:          "account",
		Required:      true,
		CollectionId:  accountCollection.Id,
		MaxSelect:     1,
		CascadeDelete: true,
	})
	addOrUpdateField(collection, &core.TextField{
		Name:     "token",
		Required: false,
	})
	addOrUpdateField(collection, &core.DateField{
		Name:     "expires_at",
		Required: false,
	})
	addOrUpdateField(collection, &core.AutodateField{
		Name:     "created",
		OnCreate: true,
	})

	// validate and submit (internally it calls app.SaveCollection(collection) in a transaction)
	if err := app.Save(collection); err != nil {
		return nil, err
	}
	return collection, nil
}

func initNATSAuthK8sAccessCollection(_ context.Context,
	app core.App,
	_ *slog.Logger,
	rule string,
	accountCollection *core.Collection) (*core.Collection, error) {

	collection, err := app.FindCollectionByNameOrId("nats_auth_k8s_access")

	if err == sql.ErrNoRows {
		collection = core.NewBaseCollection("nats_auth_k8s_access")
	}
	if err != nil && err != sql.ErrNoRows {
		return nil, err
	}

	// the account relation only has a `teams` field when teams are enabled,
	// so only reference it in the rules in that case
	accountTeamsRule := ""
	if accountCollection.Fields.GetByName("teams") != nil {
		accountTeamsRule = " && (account.teams:length = 0 || account.teams.members.id ?= @request.auth.id)"
	}

	collection.ListRule = types.Pointer(rule + accountTeamsRule)
	collection.ViewRule = types.Pointer(rule + accountTeamsRule)
	collection.CreateRule = types.Pointer(rule + accountTeamsRule)
	collection.UpdateRule = types.Pointer(rule + accountTeamsRule)
	collection.DeleteRule = types.Pointer(rule + accountTeamsRule)
	collection.Indexes = types.JSONArray[string]{
		"create unique index nats_auth_k8s_access_unique_acc_cluster_ns on nats_auth_k8s_access (account,cluster,namespace)",
	}

	addOrUpdateField(collection, &core.RelationField{
		Name:          "account",
		Required:      true,
		CollectionId:  accountCollection.Id,
		MaxSelect:     1,
		CascadeDelete: true,
	})

	addOrUpdateField(collection, &core.TextField{
		Name:     "cluster",
		Required: true,
	})

	addOrUpdateField(collection, &core.TextField{
		Name:     "namespace",
		Required: true,
	})

	// validate and submit (internally it calls app.SaveCollection(collection) in a transaction)
	if err := app.Save(collection); err != nil {
		return nil, err
	}
	return collection, nil
}

func addOrUpdateField(form *core.Collection, field core.Field) {
	if f := form.Fields.GetByName(field.GetName()); f != nil {
		field.SetId(f.GetId())
	}

	form.Fields.Add(field)
}
