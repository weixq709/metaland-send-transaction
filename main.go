package main

import (
	"context"
	"flag"
	"fmt"
	"math/big"
	"strconv"
	"strings"
	"time"

	"github.com/ethereum/go-ethereum/common"
	"github.com/ethereum/go-ethereum/core/types"
	"github.com/ethereum/go-ethereum/crypto"
	"github.com/ethereum/go-ethereum/ethclient"
)

const usageText = `Usage:
  go run main.go -mode <mode> [options] [arguments]

Modes:
  query-block    Query block information
  transfer       Send transaction

Options:
  -mode         The interaction mode (query-block, transfer)
  -privateKey   The sender's private key (required for transfer mode)
  -to           The recipient address (required for transfer mode)
  -amount       The amount to transfer (required for transfer mode)
  -url

Examples:
  Query block:
	go run main.go -mode query-block <blockNumber>

  Transfer(Anvil):
	go run main.go -mode transfer -privateKey <privateKey> -to <toAddress> -amount <amount>

  Transfer(Sepolia): 
	go run main.go -mode transfer -privateKey <privateKey> -to <toAddress> -amount <amount> -url <URL>

`

func usage() {
	fmt.Print(usageText)
}
func main() {
	var (
		mode       = flag.String("mode", "", "The interaction mode (query-block, transfer)")
		privateKey = flag.String("privateKey", "", "The sender's private key (required for transfer mode)")
		to         = flag.String("to", "", "The recipient address (required for transfer mode)")
		amount     = flag.String("amount", "", "The amount to transfer (required for transfer mode)")
		url        = flag.String("url", "http://localhost:8545", "rpc url")
	)

	flag.Parse()

	if *mode == "" {
		usage()
		return
	}

	switch *mode {
	case "query-block":
		blockNumber, err := strconv.Atoi(flag.Arg(0))
		if err != nil {
			fmt.Printf("Error parsing block number: %s\n", err)
			return
		}
		if blockNumber == 0 {
			usage()
			return
		}
		queryBlock(*url, blockNumber)
	case "transfer":
		transfer(*url, *privateKey, *to, *amount)
	default:
		usage()
	}
}

func queryBlock(url string, blockNumber int) {
	client, err := getClient(url)
	if err != nil {
		fmt.Printf("Error getting client: %s\n", err)
		return
	}
	defer client.Close()

	fmt.Printf("Querying block #%d...\n\n", blockNumber)
	block, err := client.BlockByNumber(context.Background(), big.NewInt(int64(blockNumber)))
	if err != nil {
		fmt.Printf("Error querying block %d: %s\n", blockNumber, err)
		return
	}

	fmt.Println("Block hash:", block.Hash().Hex())
	fmt.Println("timestamp: ", block.Time())
	fmt.Println("Transaction count: ", len(block.Transactions()))
}

func transfer(url string, privateKey string, to string, amount string) {
	client, err := getClient(url)
	if err != nil {
		fmt.Printf("Error getting client: %s\n", err)
		return
	}
	defer client.Close()
	if privateKey == "" {
		fmt.Printf("The privateKey is empty")
		usage()
		return
	}

	if to == "" {
		fmt.Printf("You must provide a recipient address\n")
		usage()
		return
	}

	if amount == "" {
		fmt.Printf("No amount to transfer %s\n", to)
		usage()
		return
	}
	privateKey = strings.TrimPrefix(privateKey, "0x")

	receiver := common.HexToAddress(to)
	chainId, err := client.ChainID(context.Background())
	if err != nil {
		fmt.Printf("Error getting chain id: %s\n", err)
		return
	}

	// 是否支持新的计费模型
	supportNewModel := isSupportNewModel(client)

	// 1. 获取发送人地址
	senderECDSA, err := crypto.HexToECDSA(privateKey)
	if err != nil {
		fmt.Printf("Error getting private key: %s\n", err)
		return
	}
	sender := crypto.PubkeyToAddress(senderECDSA.PublicKey)
	nonce, err := client.PendingNonceAt(context.Background(), sender)
	if err != nil {
		fmt.Printf("Error getting nonce: %s\n", err)
		return
	}

	tipPrice, _ := client.SuggestGasTipCap(context.Background())
	gasPrice, _ := client.SuggestGasPrice(context.Background())
	gasLimit := uint64(21000)
	// 如果是小数转为wei，否则单位直接为wei
	parsedAmount, err := getAmount(amount)
	if err != nil {
		fmt.Printf("Error parsing amount: %s\n", err)
		return
	}

	// 2. 构建交易
	var tx *types.Transaction
	if supportNewModel {
		tx = types.NewTx(&types.DynamicFeeTx{
			ChainID:   chainId,
			Nonce:     nonce,
			GasTipCap: tipPrice,
			GasFeeCap: gasPrice,
			Gas:       gasLimit,
			To:        &receiver,
			Value:     parsedAmount,
			Data:      nil,
		})
	} else {
		tx = types.NewTx(&types.LegacyTx{
			Nonce:    nonce,
			To:       &receiver,
			Value:    parsedAmount,
			Gas:      gasLimit,
			GasPrice: gasPrice,
			Data:     nil,
		})
	}

	// 3. 发送人对交易进行签名
	signedTx, err := types.SignTx(tx, types.NewLondonSigner(chainId), senderECDSA)
	if err != nil {
		fmt.Printf("Error signing transaction: %s\n", err)
		return
	}

	// 4. 发送交易
	fmt.Printf("Transfer %d(wei) to %s...\n", parsedAmount, sender.Hex())
	err = client.SendTransaction(context.Background(), signedTx)
	if err != nil {
		fmt.Printf("Error sending transaction: %s\n", err)
		return
	}

	// 5. 查询回执
	txHash := signedTx.Hash()
	fmt.Printf("Transaction hash: %s\n", txHash.Hex())
	var receipt *types.Receipt
	receipt, _ = getReceipt(client, txHash)

	//等待交易完成
	ticker := time.NewTicker(3 * time.Second)
	defer ticker.Stop()

	// 交易是否完成
	complete := false
	for !complete {
		select {
		case <-ticker.C:
			receipt, err = getReceipt(client, txHash)
			if err != nil {
				continue
			}
			if receipt != nil {
				complete = true
			}
		}
	}

	// 判断交易结果，成功或失败
	if receipt.Status == types.ReceiptStatusSuccessful {
		fmt.Println("Transaction successful")
	} else {
		fmt.Println("Transaction failure")
	}
}

func getReceipt(client *ethclient.Client, txHash common.Hash) (*types.Receipt, error) {
	receipt, err := client.TransactionReceipt(context.Background(), txHash)
	if err != nil {
		return nil, err
	}
	return receipt, nil
}

func getAmount(rawAmount string) (*big.Int, error) {
	if strings.Contains(rawAmount, ".") {
		amount, err := strconv.ParseFloat(rawAmount, 64)
		if err != nil {
			return nil, fmt.Errorf("Error parsing amount: %s\n", err)
		}
		newAmount, _ := new(big.Float).Mul(big.NewFloat(amount), big.NewFloat(1e18)).Int(nil)
		return newAmount, nil
	} else {
		newAmount := new(big.Int)
		newAmount.SetString(rawAmount, 10)
		return newAmount, nil
	}
}

func isSupportNewModel(client *ethclient.Client) bool {
	header, err := client.HeaderByNumber(context.Background(), nil)
	if err != nil {
		fmt.Printf("Error getting header: %s\n", err)
	}
	return header.BaseFee == nil
}

func getClient(url string) (*ethclient.Client, error) {
	ctx, cancel := context.WithTimeout(context.Background(), time.Second*10)
	defer cancel()

	client, err := ethclient.DialContext(ctx, url)
	if err != nil {
		return nil, err
	}
	return client, nil
}
